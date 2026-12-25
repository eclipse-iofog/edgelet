//go:build linux && cgo

package containerd

import "testing"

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
