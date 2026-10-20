package natswatch

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const acctA = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
const acctB = "ABBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"

func TestJudge(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		o    Observation
		want string
	}{
		{"unreadable", Observation{Err: "no nats-server is running"}, StateUnknown},
		{"loaded", Observation{ConfMtime: t0, LoadTime: t0.Add(time.Second), Loaded: map[string]bool{acctA: true}, JWTs: []string{acctA}}, StateOK},
		{"within the slack", Observation{ConfMtime: t0.Add(Slack), LoadTime: t0}, StateOK},
		{"refused reload", Observation{ConfMtime: t0.Add(Slack + time.Second), LoadTime: t0}, StateNotLoaded},
		{"account on disk not held, and a fetch failed", Observation{ConfMtime: t0, LoadTime: t0, Loaded: map[string]bool{acctA: true}, JWTs: []string{acctA, acctB}, FetchFailed: "Account fetch failed: fetching jwt timed out"}, StateAccountNotLoaded},
		{"account on disk not held, no client asked for it", Observation{ConfMtime: t0, LoadTime: t0, Loaded: map[string]bool{acctA: true}, JWTs: []string{acctA, acctB}}, StateOK},
		{"no account held at all is not judged", Observation{ConfMtime: t0, LoadTime: t0, Loaded: map[string]bool{}, JWTs: []string{acctA}}, StateOK},
		{"stale copy first", Observation{ConfMtime: t0.Add(time.Hour), LoadTime: t0, Stale: []string{"nats-server-conf-node-25"}}, StateProjectionStale},
	}
	for _, c := range cases {
		if got, detail := Judge(c.o); got != c.want {
			t.Errorf("%s: got %s (%s), want %s", c.name, got, detail, c.want)
		}
	}
}

type fake struct {
	now      time.Time
	obs      Observation
	uuid     string
	restarts int
	resyncs  int
}

func (f *fake) watcher() *Watcher {
	return New(Actions{
		Locate:  func() string { return f.uuid },
		Probe:   func(string) Observation { return f.obs },
		Resync:  func() { f.resyncs++ },
		Restart: func(string) error { f.restarts++; return errors.New("ignored") },
		Now:     func() time.Time { return f.now },
	})
}

func TestARefusedReloadIsRepairedOnceAfterTheGrace(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	f := &fake{now: t0, uuid: "nats-ms", obs: Observation{ConfMtime: t0, LoadTime: t0.Add(-time.Hour)}}
	w := f.watcher()
	w.Tick()
	if r := w.Current(); r == nil || r.State != StateNotLoaded || r.Since != t0.Unix() {
		t.Fatalf("report %+v", r)
	}
	f.now = t0.Add(Grace - time.Second)
	w.Tick()
	if f.restarts != 0 {
		t.Fatalf("restarted before the grace: %d", f.restarts)
	}
	f.now = t0.Add(Grace)
	w.Tick()
	f.now = t0.Add(3 * Grace)
	w.Tick() // the server refuses the file at start too: still not loaded
	if f.restarts != 1 {
		t.Fatalf("restarts = %d, want exactly 1 for one file version", f.restarts)
	}
	if r := w.Current(); r.Since != t0.Unix() {
		t.Fatalf("since moved while the state held: %+v", r)
	}
	// A new file version is a new finding.
	f.obs.ConfMtime = t0.Add(4 * Grace)
	f.now = t0.Add(5 * Grace)
	w.Tick()
	if f.restarts != 2 {
		t.Fatalf("restarts = %d, want 2 after a new file version", f.restarts)
	}
}

func TestAStaleCopyIsSyncedNotRestarted(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	f := &fake{now: t0, uuid: "nats-ms", obs: Observation{Stale: []string{"nats-jwt-dir-node-25"}}}
	w := f.watcher()
	w.Tick()
	f.now = t0.Add(Grace)
	w.Tick()
	if f.resyncs != 1 || f.restarts != 0 {
		t.Fatalf("resyncs %d restarts %d", f.resyncs, f.restarts)
	}
}

func TestUnknownAndOKAreNeverRepaired(t *testing.T) {
	t0 := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	f := &fake{now: t0, uuid: "nats-ms", obs: Observation{Err: "its monitoring endpoint does not answer"}}
	w := f.watcher()
	for i := 0; i < 5; i++ {
		f.now = t0.Add(time.Duration(i) * Grace)
		w.Tick()
	}
	if f.restarts+f.resyncs != 0 {
		t.Fatalf("repaired an unknown state")
	}
}

func TestNoNATSNoReport(t *testing.T) {
	f := &fake{now: time.Now()}
	w := f.watcher()
	w.Tick()
	if w.Current() != nil {
		t.Fatal("a node without NATS reported natsConfig")
	}
}

func TestParseArgs(t *testing.T) {
	conf, port := ParseArgs(strings.Fields("/home/runner/bin/nats-server -c /etc/nats/config/server.conf -m 8222"))
	if conf != "/etc/nats/config/server.conf" || port != 8222 {
		t.Fatalf("got %q %d", conf, port)
	}
	conf, port = ParseArgs([]string{"nats-server", "--config=/x.conf", "--http_port=9000"})
	if conf != "/x.conf" || port != 9000 {
		t.Fatalf("got %q %d", conf, port)
	}
}

func TestLocalAddress(t *testing.T) {
	trie := `Main:
  +-- 0.0.0.0/0 3 0 5
     |-- 0.0.0.0
        /0 universe UNICAST
     +-- 127.0.0.0/8 2 0 2
        |-- 127.0.0.1
           /32 host LOCAL
     |-- 172.18.0.0
        /16 link UNICAST
     |-- 172.18.0.24
        /32 host LOCAL
`
	if got := LocalAddress(trie); got != "172.18.0.24" {
		t.Fatalf("got %q", got)
	}
}

func TestResolverDirAndStaleCopies(t *testing.T) {
	conf := "jetstream {}\nresolver: {\n  type: full\n  dir: \"/home/runner/nats/jwt\"\n  interval: \"10m\"\n}\n"
	if m := resolverDir.FindStringSubmatch(conf); m == nil || m[1] != "/home/runner/nats/jwt" {
		t.Fatalf("resolver dir: %v", m)
	}

	root := t.TempDir()
	old := volumesRoot
	volumesRoot = root
	defer func() { volumesRoot = old }()
	link := func(dir, target string) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "..data")); err != nil {
			t.Fatal(err)
		}
	}
	copies := filepath.Join(root, "microservices", "ms1", "volumes", "edgelet.iofog.org~configmap")
	link(filepath.Join(root, "configMaps", "nats-server-conf-n"), "..v2")
	link(filepath.Join(copies, "nats-server-conf-n"), "..v1")
	link(filepath.Join(root, "configMaps", "nats-jwt-dir-n"), "..v5")
	link(filepath.Join(copies, "nats-jwt-dir-n"), "..v5")
	if got := staleCopies("ms1"); len(got) != 1 || got[0] != "nats-server-conf-n" {
		t.Fatalf("stale %v", got)
	}
}

func TestFetchFailedReadsOnlySinceTheLastStart(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "0.log")
	write := func(text string) {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("[1] Server is ready\n[1] Account fetch failed: fetching jwt timed out\n[2] Server is ready\n[2] something else\n")
	if got := fetchFailed(p); got != "" {
		t.Errorf("a failure before the last start counted: %q", got)
	}
	write("[2] Server is ready\n[2] Account fetch failed: fetching jwt timed out\n")
	if got := fetchFailed(p); !strings.HasPrefix(got, "Account fetch failed") {
		t.Errorf("a failure since the last start was missed: %q", got)
	}
	if got := fetchFailed(filepath.Join(dir, "missing.log")); got != "" {
		t.Errorf("a missing log reported %q", got)
	}
}
