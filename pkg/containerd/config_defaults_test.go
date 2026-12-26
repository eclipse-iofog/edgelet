//go:build linux && cgo

package containerd

import "testing"

func TestGenerateConfigCollectsNoFrequentStats(t *testing.T) {
	plugins, ok := generateConfig()["plugins"].(map[string]any)
	if !ok {
		t.Fatal("no plugins")
	}
	runtime, ok := plugins["io.containerd.cri.v1.runtime"].(map[string]any)
	if !ok {
		t.Fatal("no CRI runtime plugin")
	}
	images, ok := plugins["io.containerd.cri.v1.images"].(map[string]any)
	if !ok {
		t.Fatal("no CRI image plugin")
	}
	// The runtime plugin takes a duration, the image plugin seconds.
	if got := runtime["stats_collect_period"]; got != "24h0m0s" {
		t.Errorf("runtime stats_collect_period %v, want 24h0m0s", got)
	}
	if got := images["stats_collect_period"]; got != 86400 {
		t.Errorf("images stats_collect_period %v, want 86400", got)
	}
}

func TestGenerateConfigContainerDefaults(t *testing.T) {
	prev := containerDefaults
	t.Cleanup(func() { containerDefaults = prev })
	for _, test := range []struct {
		defaults ContainerDefaults
		profile  string
	}{
		{ContainerDefaults{}, ""},
		{ContainerDefaults{Seccomp: true}, "runtime/default"},
		{ContainerDefaults{Seccomp: true, SELinux: true}, "runtime/default"},
	} {
		SetContainerDefaults(test.defaults)
		plugins, ok := generateConfig()["plugins"].(map[string]any)
		if !ok {
			t.Fatal("no plugins")
		}
		runtime, ok := plugins["io.containerd.cri.v1.runtime"].(map[string]any)
		if !ok {
			t.Fatal("no CRI runtime plugin")
		}
		if runtime["unset_seccomp_profile"] != test.profile || runtime["enable_selinux"] != test.defaults.SELinux {
			t.Errorf("%+v: profile %v, enable_selinux %v", test.defaults, runtime["unset_seccomp_profile"], runtime["enable_selinux"])
		}
	}
}
