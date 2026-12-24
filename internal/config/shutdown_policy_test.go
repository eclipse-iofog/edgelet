package config

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/constants"
)

func TestDefaultShutdownPolicy(t *testing.T) {
	if got := DefaultShutdownPolicy(constants.EngineDocker); got != ShutdownPolicyLeaveRunning {
		t.Fatalf("docker default: got %q want %q", got, ShutdownPolicyLeaveRunning)
	}
	if got := DefaultShutdownPolicy(constants.EnginePodman); got != ShutdownPolicyLeaveRunning {
		t.Fatalf("podman default: got %q want %q", got, ShutdownPolicyLeaveRunning)
	}
	if got := DefaultShutdownPolicy(constants.EngineEdgelet); got != ShutdownPolicyLeaveRunning {
		t.Fatalf("edgelet default: got %q want %q", got, ShutdownPolicyLeaveRunning)
	}
}

func TestLeaveRunningOnControlStop(t *testing.T) {
	cfg := GetInstance()
	origEngine := cfg.ContainerEngine
	origPolicy := cfg.ShutdownPolicy
	t.Cleanup(func() {
		cfg.ContainerEngine = origEngine
		cfg.ShutdownPolicy = origPolicy
	})

	cfg.ContainerEngine = constants.EngineDocker
	cfg.ShutdownPolicy = ""
	if !cfg.LeaveRunningOnControlStop() {
		t.Fatal("expected docker implicit leave-running")
	}

	cfg.ContainerEngine = constants.EngineEdgelet
	cfg.ShutdownPolicy = ""
	if !cfg.LeaveRunningOnControlStop() {
		t.Fatal("expected edgelet implicit leave-running")
	}

	cfg.ShutdownPolicy = ShutdownPolicyDrainAll
	if cfg.LeaveRunningOnControlStop() {
		t.Fatal("expected explicit drain-all")
	}
}

func TestShutdownDrainTimeout(t *testing.T) {
	cfg := GetInstance()
	orig := cfg.ShutdownGracePeriodSeconds
	t.Cleanup(func() { cfg.ShutdownGracePeriodSeconds = orig })

	cfg.ShutdownGracePeriodSeconds = 45
	if got := cfg.ShutdownDrainTimeout(); got != 45 {
		t.Fatalf("got %d want 45", got)
	}
}
