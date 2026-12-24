package dnsresolver

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// startTestResolver starts a resolver whose bind succeeds once bridgeUp is true.
// The returned channel gets one value per successful bind.
func startTestResolver(t *testing.T, bridgeUp *atomic.Bool, provider RuntimeSnapshotProvider) (*Resolver, <-chan struct{}) {
	t.Helper()
	r := newTestResolver()
	r.snapshotPath = filepath.Join(t.TempDir(), "snapshot.json")
	bound := make(chan struct{}, 8)
	r.startScopeServerFn = func(scope Scope, addr string) error {
		if !bridgeUp.Load() {
			return errors.New("cannot assign requested address")
		}
		r.mu.Lock()
		r.servers[scope] = &serverSet{addr: addr}
		r.mu.Unlock()
		bound <- struct{}{}
		return nil
	}
	r.SetRuntimeSnapshotProvider(provider)
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	waitFor(t, "first reconcile", func() bool { return r.reconcileRuns.Load() > 0 })
	return r, bound
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func nothingRuns(context.Context) ([]WorkloadRecord, error) { return nil, nil }

// After a boot nothing runs, so the first reconcile leaves the listener off. The
// first container that joins the bridge must turn it on, not the next reconcile.
func TestListenerStartsWithFirstBridgeWorkload(t *testing.T) {
	var bridgeUp atomic.Bool
	r, bound := startTestResolver(t, &bridgeUp, nothingRuns)
	if r.isScopeEnabled(ScopeManaged) {
		t.Fatal("listener enabled without workloads")
	}

	bridgeUp.Store(true)
	r.UpsertWorkload(WorkloadRecord{UUID: "router", Application: "app", Name: "router", IP: "172.18.0.2"})

	select {
	case <-bound:
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not start when the first workload joined the bridge")
	}
}

func TestHostNetworkWorkloadDoesNotStartListener(t *testing.T) {
	var bridgeUp atomic.Bool
	bridgeUp.Store(true)
	r, bound := startTestResolver(t, &bridgeUp, nothingRuns)

	r.UpsertWorkload(WorkloadRecord{UUID: "router", Application: "app", Name: "router", HostNetwork: true})

	select {
	case <-bound:
		t.Fatal("listener started for a host-network workload")
	case <-time.After(100 * time.Millisecond):
	}
	if r.isScopeEnabled(ScopeManaged) {
		t.Fatal("listener enabled for a host-network workload")
	}
}

// The listener now starts early, so names from before the reboot must be gone.
func TestReconcileDropsRestoredRecordsWhenNothingRuns(t *testing.T) {
	r := newTestResolver()
	r.applySnapshotRecords([]WorkloadRecord{{UUID: "old", Application: "app", Name: "nats", IP: "172.18.0.9", Active: true}})
	r.SetRuntimeSnapshotProvider(nothingRuns)

	r.runReconcileOnce(context.Background())

	if known, answers, _ := r.resolveInternal(ScopeManaged, "app.nats", 1); known || len(answers) != 0 {
		t.Fatalf("a record from before the reboot still answers: %v", answers)
	}
}

// A reconcile that read the runtime state before a container was registered must
// neither drop the container nor stop the listener.
func TestReconcileKeepsWorkloadRegisteredDuringRead(t *testing.T) {
	r := newTestResolver()
	r.started = true
	rec := WorkloadRecord{UUID: "router", Application: "app", Name: "router", IP: "172.18.0.2", Active: true, Scope: ScopeManaged}
	reads := 0
	r.SetRuntimeSnapshotProvider(func(context.Context) ([]WorkloadRecord, error) {
		reads++
		if reads == 1 {
			r.UpsertWorkload(rec)
			return nil, nil
		}
		return []WorkloadRecord{rec}, nil
	})

	r.runReconcileOnce(context.Background())

	if reads != 2 {
		t.Fatalf("runtime state read %d times, want 2", reads)
	}
	if !r.isScopeEnabled(ScopeManaged) {
		t.Fatal("listener was turned off")
	}
	if known, answers, _ := r.resolveInternal(ScopeManaged, "app.router", 1); !known || len(answers) != 1 {
		t.Fatalf("workload was dropped: known=%v answers=%v", known, answers)
	}
}

func TestReconcileGivesUpWhileWorkloadsKeepChanging(t *testing.T) {
	r := newTestResolver()
	r.started = true
	reads := int64(0)
	r.SetRuntimeSnapshotProvider(func(context.Context) ([]WorkloadRecord, error) {
		reads++
		r.UpsertWorkload(WorkloadRecord{UUID: "ms", Application: "app", Name: "svc", IP: "172.18.0.2", StartedAt: reads})
		return nil, nil
	})

	r.runReconcileOnce(context.Background())

	if reads != reconcileReadAttempts {
		t.Fatalf("runtime state read %d times, want %d", reads, reconcileReadAttempts)
	}
	if _, ok := r.workloads["ms"]; !ok || !r.isScopeEnabled(ScopeManaged) {
		t.Fatal("an outdated read was applied")
	}
}

// Workloads that register while reconciles run must never be lost. The provider reads
// the same list that the workloads are added to first, as the engine does.
func TestReconcileNeverDropsConcurrentRegistration(t *testing.T) {
	r := newTestResolver()
	r.started = true
	var mu sync.Mutex
	var running []WorkloadRecord
	r.SetRuntimeSnapshotProvider(func(context.Context) ([]WorkloadRecord, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(running), nil
	})

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				r.runReconcileOnce(context.Background())
			}
		}
	}()
	const count = 500
	for i := range count {
		rec := WorkloadRecord{UUID: strconv.Itoa(i), Application: "app", Name: "ms" + strconv.Itoa(i), IP: "172.18.0.2", Scope: ScopeManaged}
		mu.Lock()
		running = append(running, rec)
		mu.Unlock()
		r.UpsertWorkload(rec)
		r.mu.RLock()
		known := len(r.workloads)
		r.mu.RUnlock()
		if known != i+1 {
			t.Errorf("%d workloads known after registering %d", known, i+1)
			break
		}
	}
	close(stop)
	<-done
	if !r.isScopeEnabled(ScopeManaged) {
		t.Fatal("listener was turned off")
	}
}
