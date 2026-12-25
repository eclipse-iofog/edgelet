package security

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSeccomp(t *testing.T) {
	root := t.TempDir()
	put(t, root, "proc/self/status", "Name:\tx\nNoNewPrivs:\t0\n")
	if Seccomp(root) {
		t.Fatal("a kernel without seccomp counts as one with it")
	}
	put(t, root, "proc/self/status", "Name:\tx\nSeccomp:\t0\n")
	if !Seccomp(root) {
		t.Fatal("seccomp not found")
	}
}

func TestAppArmor(t *testing.T) {
	root := t.TempDir()
	want := func(state AppArmorState) {
		t.Helper()
		if got := AppArmor(root); got != state {
			t.Fatalf("got %d, want %d", got, state)
		}
	}
	want(AppArmorOff)
	put(t, root, "sys/kernel/security/apparmor/profiles", "")
	put(t, root, "sys/module/apparmor/parameters/enabled", "N\n")
	want(AppArmorOff)
	put(t, root, "sys/module/apparmor/parameters/enabled", "Y\n")
	want(AppArmorNoParser)
	put(t, root, "sbin/apparmor_parser", "")
	want(AppArmorOn)
}

func TestLabels(t *testing.T) {
	ready := SELinuxHost{Enabled: true, Enforcing: true, Policy: true, Process: daemonType}
	noPolicy := SELinuxHost{Enabled: true, Enforcing: true, Process: "unconfined_service_t"}
	wrongType := SELinuxHost{Enabled: true, Enforcing: true, Policy: true, Process: "unconfined_service_t"}
	for name, test := range map[string]struct {
		host              SELinuxHost
		wanted            bool
		labels, warn, err bool
	}{
		"no SELinux":      {},
		"no SELinux, on":  {wanted: true, err: true},
		"ready, on":       {host: ready, wanted: true, labels: true},
		"ready, off":      {host: ready, warn: true},
		"no policy, on":   {host: noPolicy, wanted: true, warn: true},
		"no policy, off":  {host: noPolicy, warn: true},
		"wrong type, on":  {host: wrongType, wanted: true, warn: true},
		"permissive, off": {host: SELinuxHost{Enabled: true}, warn: true},
		"permissive, on":  {host: SELinuxHost{Enabled: true, Policy: true, Process: daemonType}, wanted: true, labels: true},
	} {
		labels, warning, err := Labels(test.host, test.wanted)
		if labels != test.labels || (warning != "") != test.warn || (err != nil) != test.err {
			t.Errorf("%s: labels %t, warning %q, error %v", name, labels, warning, err)
		}
	}
}

func TestModuleFollowsDiskDirectory(t *testing.T) {
	standard := module("/usr/local/bin/edgelet", "/var/lib/edgelet/")
	if strings.Count(standard, "(") != strings.Count(standard, ")") {
		t.Fatal("unbalanced parentheses")
	}
	for _, line := range []string{
		`(filecon "/usr/local/bin/edgelet" file (system_u object_r container_runtime_exec_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet/data(/.*)?" any (system_u object_r edgelet_data_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet/volumes(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
		`(filecon "/run/edgelet/hosts(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet-containerd/root/[^/]*/snapshots/[^/]*/.*" any ())`,
		`(typetransition container_runtime_t container_var_run_t dir "resolv" container_file_t)`,
	} {
		if strings.Count(standard, line+"\n") != 1 {
			t.Errorf("not once in the module: %s", line)
		}
	}
	if strings.Contains(standard, `container_var_lib_t dir "`) {
		t.Error("a rule for a common directory name also changes the files of Podman and k3s")
	}
	moved := module("/usr/local/bin/edgelet", "/mnt/disk.1")
	for _, line := range []string{
		`(filecon "/mnt/disk\.1(/.*)?" any (system_u object_r container_var_lib_t ((s0) (s0))))`,
		`(filecon "/mnt/disk\.1/knowledge(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet/data(/.*)?" any (system_u object_r edgelet_data_t ((s0) (s0))))`,
	} {
		if !strings.Contains(moved, line) {
			t.Errorf("not in the module: %s", line)
		}
	}
}

func TestCheckPath(t *testing.T) {
	for path, ok := range map[string]bool{"/srv/edgelet": true, "/": false, "/var/lib/": false, "/srv/a b": false, "": false, "edgelet": false, "/srv/a\"b": false} {
		if err := checkPath(path); (err == nil) != ok {
			t.Errorf("%q: %v", path, err)
		}
	}
}

func TestLabelType(t *testing.T) {
	for label, want := range map[string]string{"system_u:system_r:container_t:s0:c1,c2": "container_t", "": "", "x": ""} {
		if got := labelType(label); got != want {
			t.Errorf("%q: %q", label, got)
		}
	}
}
