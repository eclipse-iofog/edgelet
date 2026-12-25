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
	ready := SELinuxHost{Enabled: true, Enforcing: true, Policy: true, Process: serverType}
	noPolicy := SELinuxHost{Enabled: true, Enforcing: true, Process: "unconfined_service_t"}
	wrongType := SELinuxHost{Enabled: true, Enforcing: true, Policy: true, Process: "unconfined_service_t"}
	permissive := func(host SELinuxHost) SELinuxHost {
		host.Enforcing = false
		return host
	}
	for name, test := range map[string]struct {
		host              SELinuxHost
		set, value        bool
		labels, warn, err bool
	}{
		"no SELinux":                          {},
		"no SELinux, turned on":               {set: true, value: true, err: true},
		"no SELinux, turned off":              {set: true},
		"enforcing, ready":                    {host: ready, labels: true},
		"enforcing, ready, turned off":        {host: ready, set: true, warn: true},
		"enforcing, no policy":                {host: noPolicy, err: true},
		"enforcing, no policy, turned off":    {host: noPolicy, set: true, warn: true},
		"enforcing, wrong type":               {host: wrongType, err: true},
		"permissive, ready":                   {host: permissive(ready), labels: true},
		"permissive, no policy":               {host: permissive(noPolicy), warn: true},
		"permissive, no policy, turned on":    {host: permissive(noPolicy), set: true, value: true, err: true},
		"permissive, no policy, turned off":   {host: permissive(noPolicy), set: true},
		"permissive, wrong type, not set":     {host: permissive(wrongType), warn: true},
		"enforcing, ready, turned on as well": {host: ready, set: true, value: true, labels: true},
	} {
		labels, warning, err := Labels(test.host, test.set, test.value)
		if labels != test.labels || (warning != "") != test.warn || (err != nil) != test.err {
			t.Errorf("%s: labels %t, warning %q, error %v", name, labels, warning, err)
		}
	}
}

func TestModuleFollowsSettings(t *testing.T) {
	standard := module("/usr/local/bin/edgelet-kube", Dirs{Data: "/var/lib/edgelet-kube", Storage: "/var/lib/edgelet-kube/storage"})
	if strings.Count(standard, "(") != strings.Count(standard, ")") {
		t.Fatal("unbalanced parentheses")
	}
	// Podman keeps its images in "storage", and the policy of k3s has a rule for "data".
	for _, name := range []string{`dir "storage"`, `dir "data"`} {
		if strings.Contains(standard, name) {
			t.Fatalf("a rule for %s affects other software", name)
		}
	}
	for _, line := range []string{
		`(filecon "/usr/local/bin/edgelet-kube" file (system_u object_r container_runtime_exec_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet-kube/data(/.*)?" any (system_u object_r edgelet_kube_data_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet-kube/agent/containerd/[^/]*/snapshots/[^/]*/.*" any ())`,
		`(filecon "/var/lib/edgelet-kube/storage(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
	} {
		if strings.Count(standard, line+"\n") != 1 {
			t.Errorf("not once in the module: %s", line)
		}
	}
	moved := module("/usr/local/bin/edgelet-kube", Dirs{Data: "/srv/kube.1/", Storage: "/data/volumes"})
	for _, line := range []string{
		`(filecon "/srv/kube\.1(/.*)?" any (system_u object_r container_var_lib_t ((s0) (s0))))`,
		`(filecon "/srv/kube\.1/agent/kubelet/pods(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
		`(filecon "/data/volumes(/.*)?" any (system_u object_r container_file_t ((s0) (s0))))`,
		`(filecon "/var/lib/edgelet-kube(/.*)?" any (system_u object_r container_var_lib_t ((s0) (s0))))`,
	} {
		if !strings.Contains(moved, line) {
			t.Errorf("not in the module: %s", line)
		}
	}
}

func TestCheckPath(t *testing.T) {
	for path, ok := range map[string]bool{"/srv/kube": true, "/": false, "": false, "kube": false, "/srv/a\"b": false, "/srv/a b": false, "/etc": false, "/var/lib/": false, "/data": true} {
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
