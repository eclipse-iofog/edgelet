package containerd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
)

func TestCgroupDriverReachesEveryRuncRuntime(t *testing.T) {
	prev := lookPathForRuntimeCatalog
	t.Cleanup(func() { lookPathForRuntimeCatalog = prev })
	lookPathForRuntimeCatalog = func(file string) (string, error) {
		switch file {
		case "runc", "nvidia-container-runtime":
			return "/usr/bin/" + file, nil
		}
		return "", errors.New("not found")
	}
	for driver, want := range map[cgroup.Driver]bool{cgroup.Systemd: true, cgroup.Cgroupfs: false} {
		t.Run(string(driver), func(t *testing.T) {
			dir := t.TempDir()
			settings, err := ParseChildArgs([]string{
				"edgelet-kube", ChildArg,
				"--address", filepath.Join(dir, "containerd.sock"),
				"--root", filepath.Join(dir, "root"),
				"--state", filepath.Join(dir, "state"),
				"--cgroup-driver=" + string(driver),
			})
			if err != nil {
				t.Fatal(err)
			}
			runtimes := map[string]any{RuntimeName: crunRuntime(settings)}
			appendDiscoveredRuntimes(runtimes, settings)
			for _, name := range []string{RuntimeName, "runc", "nvidia"} {
				runtime, ok := runtimes[name].(map[string]any)
				if !ok {
					t.Fatalf("runtime %s missing in %v", name, runtimes)
				}
				options, ok := runtime["options"].(map[string]any)
				if !ok {
					t.Fatalf("runtime %s has no options", name)
				}
				if got := options["SystemdCgroup"]; got != want {
					t.Errorf("%s SystemdCgroup %v, want %v", name, got, want)
				}
			}
		})
	}
}

func TestCgroupDriverIsRequired(t *testing.T) {
	if _, err := ParseChildArgs([]string{"edgelet-kube", ChildArg}); err == nil || !strings.Contains(err.Error(), "cgroup driver is required") {
		t.Fatalf("missing driver: %v", err)
	}
	if _, err := ParseChildArgs([]string{"edgelet-kube", ChildArg, "--cgroup-driver=other"}); err == nil {
		t.Fatal("accepted an unknown driver")
	}
}

func TestLabelsReachContainerd(t *testing.T) {
	for _, want := range []bool{false, true} {
		dir := t.TempDir()
		args := []string{
			"edgelet-kube", ChildArg,
			"--address", filepath.Join(dir, "containerd.sock"),
			"--root", filepath.Join(dir, "root"),
			"--state", filepath.Join(dir, "state"),
			"--cgroup-driver=systemd",
		}
		if want {
			args = append(args, "--selinux=true")
		}
		settings, err := ParseChildArgs(args)
		if err != nil {
			t.Fatal(err)
		}
		plugins, ok := configMap(settings, nil)["plugins"].(map[string]any)
		if !ok {
			t.Fatal("no plugins")
		}
		runtime, ok := plugins["io.containerd.cri.v1.runtime"].(map[string]any)
		if !ok {
			t.Fatal("no runtime plugin")
		}
		if got := runtime["enable_selinux"]; got != want {
			t.Errorf("enable_selinux %v, want %v", got, want)
		}
	}
}
