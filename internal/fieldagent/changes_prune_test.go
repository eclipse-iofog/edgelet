package fieldagent

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/volumereclaim"
)

func TestProcessChanges_PruneFlagInvokesImageAndModelPrune(t *testing.T) {
	var imageCalls, modelCalls, knowledgeCalls atomic.Int32
	fa := &FieldAgent{
		config: config.GetInstance(),
		state:  NewState(),
		pruneImagesFn: func() error {
			imageCalls.Add(1)
			return nil
		},
		pruneModelsFn: func() error {
			modelCalls.Add(1)
			return nil
		},
		pruneKnowledgeFn: func() error {
			knowledgeCalls.Add(1)
			return nil
		},
	}
	fa.state.SetInitialization(false)

	_ = fa.processChanges(map[string]any{"prune": true})
	if imageCalls.Load() != 1 || modelCalls.Load() != 1 || knowledgeCalls.Load() != 1 {
		t.Fatalf("expected image, model, and knowledge prune once, images=%d models=%d knowledge=%d", imageCalls.Load(), modelCalls.Load(), knowledgeCalls.Load())
	}
}

func TestProcessChanges_PruneFlagDoesNotPruneVolumes(t *testing.T) {
	var imageCalls, modelCalls, knowledgeCalls, volumeCalls atomic.Int32
	fa := &FieldAgent{
		config: config.GetInstance(),
		state:  NewState(),
		pruneImagesFn: func() error {
			imageCalls.Add(1)
			return nil
		},
		pruneModelsFn: func() error {
			modelCalls.Add(1)
			return nil
		},
		pruneKnowledgeFn: func() error {
			knowledgeCalls.Add(1)
			return nil
		},
		pruneVolumesFn: func() error {
			volumeCalls.Add(1)
			return nil
		},
	}
	fa.state.SetInitialization(false)

	_ = fa.processChanges(map[string]any{"prune": true})
	if imageCalls.Load() != 1 || modelCalls.Load() != 1 || knowledgeCalls.Load() != 1 {
		t.Fatalf("expected image, model, and knowledge prune once, images=%d models=%d knowledge=%d", imageCalls.Load(), modelCalls.Load(), knowledgeCalls.Load())
	}
	if volumeCalls.Load() != 0 {
		t.Fatalf("controller prune flag must not prune persistent volumes, got %d calls", volumeCalls.Load())
	}
}

func TestProcessChanges_PruneFlagSkippedDuringInitialization(t *testing.T) {
	var imageCalls, modelCalls, knowledgeCalls atomic.Int32
	fa := &FieldAgent{
		config: config.GetInstance(),
		state:  NewState(),
		pruneImagesFn: func() error {
			imageCalls.Add(1)
			return nil
		},
		pruneModelsFn: func() error {
			modelCalls.Add(1)
			return nil
		},
		pruneKnowledgeFn: func() error {
			knowledgeCalls.Add(1)
			return nil
		},
	}
	fa.state.SetInitialization(true)

	_ = fa.processChanges(map[string]any{"prune": true})
	if imageCalls.Load() != 0 || modelCalls.Load() != 0 || knowledgeCalls.Load() != 0 {
		t.Fatalf("expected prune skipped during initialization, images=%d models=%d knowledge=%d", imageCalls.Load(), modelCalls.Load(), knowledgeCalls.Load())
	}
}

// With EDGELET_REMOTE_PRUNE_VOLUMES set, the
// Controller's prune also reclaims the volumes of removed workloads.
func TestProcessChanges_PruneFlagPrunesVolumesWhenOptedIn(t *testing.T) {
	for _, mode := range []string{"orphans", "orphans-now"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("EDGELET_REMOTE_PRUNE_VOLUMES", mode)
			var volumeCalls atomic.Int32
			fa := &FieldAgent{
				config:           config.GetInstance(),
				state:            NewState(),
				pruneImagesFn:    func() error { return nil },
				pruneModelsFn:    func() error { return nil },
				pruneKnowledgeFn: func() error { return nil },
				pruneVolumesFn: func() error {
					volumeCalls.Add(1)
					return nil
				},
			}
			fa.state.SetInitialization(false)
			_ = fa.processChanges(map[string]any{"prune": true})
			if volumeCalls.Load() != 1 {
				t.Fatalf("mode %s: expected one volume prune, got %d", mode, volumeCalls.Load())
			}
		})
	}
}

func TestRemotePruneVolumesMode_UnknownValueIsOff(t *testing.T) {
	t.Setenv("EDGELET_REMOTE_PRUNE_VOLUMES", "everything")
	if got := remotePruneVolumesMode(); got != remotePruneVolumesOff {
		t.Fatalf("an unknown value must not destroy data: got %q", got)
	}
}

func TestRemoveEmptyWorkloadVolumeDir(t *testing.T) {
	disk := t.TempDir()
	gone := filepath.Join(disk, "volumes", "data", "uuid-a")
	kept := filepath.Join(disk, "volumes", "data", "uuid-b")
	if err := os.MkdirAll(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(kept, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	removeEmptyWorkloadVolumeDir(disk, volumereclaim.Candidate{UUID: "uuid-a", Name: "v", Scope: models.VolumeScopePrivate})
	removeEmptyWorkloadVolumeDir(disk, volumereclaim.Candidate{UUID: "uuid-b", Name: "v", Scope: models.VolumeScopePrivate})
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("the empty directory of a removed workload must go: %v", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("a directory still holding a volume must stay: %v", err)
	}
}
