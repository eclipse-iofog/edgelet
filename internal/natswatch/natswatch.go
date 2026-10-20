// Package natswatch checks that the node's NATS server runs the configuration
// the node holds, reports what it finds, and repairs it once.
//
// The Controller renders the node's NATS configuration, JWT bundle and leaf creds
// into volume mounts, and the NATS image's supervisor sends nats-server a SIGHUP
// when a file changes. Three things can still leave the server on something else:
// it refuses some reloads and keeps the old configuration (lowering JetStream
// limits, AllowNonTLS); a full resolver learns an account JWT that arrives after
// it started only on restart; and the NATS container's own copy of a volume can
// fall behind the node's (Edgelet 0027). Nothing but a log line said so.
//
// Every minute the watcher compares, as an external NATS config health check does
// from outside: the configuration file's modification time with the server's
// last successful load (/varz config_load_time), the account JWTs in the
// resolver's directory with the accounts the server holds (/accountz), and the
// container's copy of each config map with the node's. A finding that lasts a
// minute is repaired once: a stale copy is synced again, anything else restarts
// the NATS microservice, which loads the file it has. Once per finding, so a
// configuration the server refuses at start too does not restart it for ever; it
// stays reported.
package natswatch

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const moduleName = "NATS Watch"

// States reported as natsConfig.state.
const (
	StateOK               = "ok"
	StateNotLoaded        = "not-loaded"
	StateAccountNotLoaded = "account-not-loaded"
	StateProjectionStale  = "projection-stale"
	StateUnknown          = "unknown"
)

const (
	// Slack is the time between a file changing and the supervisor's SIGHUP.
	Slack = 30 * time.Second
	// Grace is how long a finding lasts before it is repaired.
	Grace = 60 * time.Second
)

// Report is what the node says about its NATS in its status (natsConfig).
type Report struct {
	State  string `json:"state"`
	Since  int64  `json:"since"`
	Detail string `json:"detail"`
}

// Observation is one look at the server and its files.
type Observation struct {
	Err       string          // set when the server or its files could not be read
	ConfMtime time.Time       // the configuration file the server was started with
	LoadTime  time.Time       // the server's last successful load
	Loaded    map[string]bool // the accounts the server holds
	JWTs      []string        // the account JWTs in the resolver's directory
	Stale     []string        // config maps whose container copy is behind the node's
	// FetchFailed is what the server logged since it last started when a client's
	// account could not be fetched ("Account fetch failed"); empty if nothing was.
	FetchFailed string
}

// Judge turns an observation into a state and a detail, in the order the health
// script uses: a stale copy explains a file that is not loaded, so it comes first.
func Judge(o Observation) (string, string) {
	if o.Err != "" {
		return StateUnknown, o.Err
	}
	if len(o.Stale) > 0 {
		return StateProjectionStale, "the container's copy of a config map is behind the node's: " + strings.Join(o.Stale, ", ")
	}
	if lag := o.ConfMtime.Sub(o.LoadTime); lag > Slack {
		return StateNotLoaded, fmt.Sprintf("the configuration file is %ds newer than the last successful load", int(lag.Seconds()))
	}
	// A full resolver loads an account the first time one of its clients connects,
	// so a JWT on disk the server does not hold yet is normal: hub-01's own
	// "controller" account has no client there and was never loaded, and the watch
	// restarted that NATS three times for it (cluster and workstation, 2026-10-20).
	// It is a finding only when the server failed to fetch an account a client asked
	// for, which is what a node whose NATS kept stale config maps ran into.
	if missing := Missing(o); len(missing) > 0 && len(o.Loaded) > 0 && o.FetchFailed != "" {
		short := make([]string, len(missing))
		for i, m := range missing {
			short[i] = m[:min(12, len(m))] + "..."
		}
		return StateAccountNotLoaded, fmt.Sprintf("%d account JWT(s) in its directory not loaded, and %q: %s", len(missing), o.FetchFailed, strings.Join(short, ", "))
	}
	return StateOK, fmt.Sprintf("running the configuration on disk, %d account(s) loaded", len(o.Loaded))
}

// Missing returns the account JWTs on disk the server does not hold, sorted.
func Missing(o Observation) []string {
	var out []string
	for _, j := range o.JWTs {
		if !o.Loaded[j] {
			out = append(out, j)
		}
	}
	sort.Strings(out)
	return out
}

// Actions are what the watcher needs from the rest of the agent.
type Actions struct {
	Locate  func() string // the NATS system microservice's uuid; "" if the node runs none
	Probe   func(uuid string) Observation
	Resync  func()                  // sync every microservice's copy of its volume mounts again
	Restart func(uuid string) error // restart a microservice
	Now     func() time.Time
}

// Watcher holds the state between ticks.
type Watcher struct {
	mu       sync.Mutex
	actions  Actions
	report   *Report
	since    time.Time
	repaired string // the finding last repaired
}

// New returns a watcher; Now defaults to time.Now.
func New(a Actions) *Watcher {
	if a.Now == nil {
		a.Now = time.Now
	}
	return &Watcher{actions: a}
}

// Current returns the last report, or nil while there is none (no NATS on the node).
func (w *Watcher) Current() *Report {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.report == nil {
		return nil
	}
	r := *w.report
	return &r
}

// Tick looks once, updates the report, and repairs a finding that has lasted Grace.
func (w *Watcher) Tick() {
	uuid := w.actions.Locate()
	if uuid == "" {
		w.mu.Lock()
		w.report = nil
		w.mu.Unlock()
		return
	}
	o := w.actions.Probe(uuid)
	state, detail := Judge(o)
	now := w.actions.Now()

	w.mu.Lock()
	if w.report == nil || w.report.State != state {
		w.since = now
		if w.report != nil || state != StateOK {
			logging.LogInfo(moduleName, fmt.Sprintf("NATS microservice %s: %s (%s)", uuid, state, detail))
		}
	}
	w.report = &Report{State: state, Since: w.since.Unix(), Detail: detail}
	finding := findingKey(state, o)
	due := state != StateOK && state != StateUnknown && now.Sub(w.since) >= Grace && finding != w.repaired
	if due {
		w.repaired = finding
	}
	w.mu.Unlock()

	if !due {
		return
	}
	if state == StateProjectionStale {
		logging.LogWarn(moduleName, fmt.Sprintf("NATS microservice %s has been %s for %s: syncing its volume copies again", uuid, state, Grace))
		w.actions.Resync()
		return
	}
	logging.LogWarn(moduleName, fmt.Sprintf("NATS microservice %s has been %s for %s (%s): restarting it once", uuid, state, Grace, detail))
	if err := w.actions.Restart(uuid); err != nil {
		logging.LogError(moduleName, fmt.Sprintf("Restarting NATS microservice %s failed", uuid), err)
	}
}

// findingKey names a finding, so the same one is repaired once and a new one
// (another file version, another missing account) again.
func findingKey(state string, o Observation) string {
	switch state {
	case StateNotLoaded:
		return fmt.Sprintf("%s|%d", state, o.ConfMtime.UnixNano())
	case StateAccountNotLoaded:
		return state + "|" + strings.Join(Missing(o), ",")
	case StateProjectionStale:
		return state + "|" + strings.Join(o.Stale, ",")
	}
	return state
}
