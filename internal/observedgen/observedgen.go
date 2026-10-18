// Package observedgen keeps, per Controller microservice, the generation this
// node last converged at.
//
// The Controller raises a microservice's generation with every change it sends
// the node. The node reports back the generation it converged at -- a task that
// created or updated the container, a reconcile pass that found it running and
// unchanged, or a failure that resending cannot fix -- and the Controller sends
// the list again while the two differ. The values are kept in the store, so a
// restart neither forgets them nor repeats a rebuild already done.
package observedgen

import (
	"sync"

	"github.com/eclipse-iofog/edgelet/internal/store"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
)

const moduleName = "Observed Generation"

// Store is where the values persist; the default is the node's SQLite store.
type Store interface {
	LoadObservedGenerations() (map[string]int64, error)
	SaveObservedGeneration(uuid string, generation int64) error
}

var (
	mu       sync.Mutex
	observed map[string]int64
	backend  Store
	loaded   bool
)

// SetStore replaces the backend (tests) and forgets what was loaded.
func SetStore(s Store) {
	mu.Lock()
	defer mu.Unlock()
	backend = s
	observed = nil
	loaded = false
}

func ensureLoaded() {
	if loaded {
		return
	}
	if observed == nil {
		observed = map[string]int64{}
	}
	s := backend
	if s == nil {
		if db := store.GetInstance(); db != nil && db.Conn() != nil {
			s = db
		}
	}
	if s == nil {
		return // store not open yet: try again on the next call
	}
	backend = s
	loaded = true
	values, err := s.LoadObservedGenerations()
	if err != nil {
		logging.LogError(moduleName, "Unable to load observed generations", err)
		return
	}
	for k, v := range values {
		if v > observed[k] {
			observed[k] = v
		}
	}
}

// Get returns the generation the node converged at, and whether it ever did.
func Get(uuid string) (int64, bool) {
	mu.Lock()
	defer mu.Unlock()
	ensureLoaded()
	g, ok := observed[uuid]
	return g, ok
}

// Stamp records that the node converged at generation. It only moves forward,
// and a generation of 0 (a Controller that sends none) records nothing.
func Stamp(uuid string, generation int64) {
	if uuid == "" || generation <= 0 {
		return
	}
	mu.Lock()
	ensureLoaded()
	if cur, ok := observed[uuid]; ok && cur >= generation {
		mu.Unlock()
		return
	}
	observed[uuid] = generation
	s := backend
	mu.Unlock()
	if s != nil {
		if err := s.SaveObservedGeneration(uuid, generation); err != nil {
			logging.LogError(moduleName, "Unable to save the observed generation of "+uuid, err)
		}
	}
}

// Snapshot returns a copy of every value.
func Snapshot() map[string]int64 {
	mu.Lock()
	defer mu.Unlock()
	ensureLoaded()
	out := make(map[string]int64, len(observed))
	for k, v := range observed {
		out[k] = v
	}
	return out
}
