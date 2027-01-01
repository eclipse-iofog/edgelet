package fieldagent

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/utils"
)

func setEdgeGuardFrequency(t *testing.T, fa *FieldAgent, seconds int64) {
	t.Helper()
	previous := fa.config.EdgeGuardFrequency
	t.Cleanup(func() { fa.config.EdgeGuardFrequency = previous })
	if failed := fa.config.SetConfig(map[string]any{"egf": seconds}); len(failed) != 0 {
		t.Fatalf("SetConfig: %v", failed)
	}
}

// Deployments set the interval first and provision the node then.
func TestProvisionPostsEdgeGuardFrequencyThatWasSetBefore(t *testing.T) {
	fa, ctl := newConfigSyncAgent(t, 10, true)
	ctl.config["edgeGuardFrequency"] = 0
	fa.config.IOFogUUID = ""
	setEdgeGuardFrequency(t, fa, 3600)
	if err := fa.Provision("key"); err != nil {
		t.Fatalf("provision: %v", err)
	}
	pollChanges(t, fa)
	if fa.config.EdgeGuardFrequency != 3600 {
		t.Errorf("edgeGuardFrequency on the node = %d, want 3600", fa.config.EdgeGuardFrequency)
	}
	ctl.mu.Lock()
	defer ctl.mu.Unlock()
	if got := ctl.config["edgeGuardFrequency"]; got != float64(3600) {
		t.Errorf("edgeGuardFrequency on the controller = %v, want 3600", got)
	}
}

func TestDeprovisionKeepsEdgeGuardFrequency(t *testing.T) {
	eng := newSlowStopEngine()
	fa := newReprovisionTestAgent(t, eng)
	setEdgeGuardFrequency(t, fa, 3600)
	if err := fa.DeprovisionWithOptions(true, DeprovisionScopeAll, false); err != nil {
		t.Fatalf("deprovision: %v", err)
	}
	close(eng.release)
	waitProvisioningIdle(t, fa)
	if err := config.LoadConfig(utils.ConfigYAMLPath); err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if fa.config.EdgeGuardFrequency != 3600 {
		t.Errorf("edgeGuardFrequency after the deprovision = %d, want 3600", fa.config.EdgeGuardFrequency)
	}
}
