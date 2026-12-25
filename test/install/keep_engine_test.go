//go:build linux

package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet"
)

const (
	edgeletURL = "unix:///run/edgelet/containerd.sock"
	dockerURL  = "unix:///var/run/docker.sock"
	podmanURL  = "unix:///run/podman/podman.sock"
	customURL  = "unix:///run/user/1000/docker.sock"
)

// stubs replace what needs root, a service manager or a real binary.
const stubs = `
detect_os() { echo linux; }
detect_init() { echo none; }
require_root() { :; }
install_dirs() { mkdir -p "$CONFIG_DIR" "$BACKUP_DIR" "$CACHE_DIR" "$SHARE_DIR"; }
stop_for_replace() { echo "stop engines: $2 to $3"; }
save_service_files() { :; }
keep_two_service_files() { :; }
restore_service_files() { return 1; }
install_init_unit() { echo "unit engine: $2"; }
install_cli_completion() { :; }
`

// node is a directory that install.sh sees as the file system of a node.
type node struct {
	t   *testing.T
	dir string
}

func newNode(t *testing.T, config, receiptEngine string) node {
	t.Helper()
	n := node{t, t.TempDir()}
	const main = "\n# ── main "
	script := string(edgelet.InstallScript)
	at := strings.LastIndex(script, main)
	if at < 0 {
		t.Fatal("install.sh has no main section")
	}
	script = script[:at] + stubs + script[at:]
	for _, path := range []string{"/etc/edgelet", "/var/backups/edgelet", "/usr/share/edgelet", "/usr/local/bin/edgelet", "/var/lib/edgelet"} {
		script = strings.ReplaceAll(script, path, n.dir+path)
	}
	n.write("install.sh", script)
	n.write("new-binary", "new")
	if config != "" {
		n.write("etc/edgelet/config.yaml", config)
	}
	if receiptEngine != "" {
		n.write("usr/local/bin/edgelet", "old")
		n.write("var/backups/edgelet/install-receipt", "installed_version=v1\ncontainer_engine="+receiptEngine+"\n")
	}
	return n
}

func (n node) write(name, content string) {
	n.t.Helper()
	path := filepath.Join(n.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		n.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		n.t.Fatal(err)
	}
}

func (n node) read(name string) string {
	n.t.Helper()
	data, err := os.ReadFile(filepath.Join(n.dir, name))
	if err != nil {
		n.t.Fatal(err)
	}
	return string(data)
}

func (n node) run(args ...string) string {
	n.t.Helper()
	args = append([]string{filepath.Join(n.dir, "install.sh"), "--version=v2", "--bin-path=" + filepath.Join(n.dir, "new-binary")}, args...)
	out, err := exec.Command("sh", args...).CombinedOutput()
	if err != nil {
		n.t.Fatalf("install.sh: %v\n%s", err, out)
	}
	return string(out)
}

func (n node) expect(out, engine, url string) {
	n.t.Helper()
	if !strings.Contains(out, "unit engine: "+engine+"\n") {
		n.t.Errorf("service is not set up for %s:\n%s", engine, out)
	}
	if receipt := n.read("var/backups/edgelet/install-receipt"); !strings.Contains(receipt, "container_engine="+engine+"\n") {
		n.t.Errorf("receipt does not say %s:\n%s", engine, receipt)
	}
	if url == "" {
		return
	}
	config := n.read("etc/edgelet/config.yaml")
	if !strings.Contains(config, "containerEngine: "+engine+"\n") || !strings.Contains(config, "containerEngineUrl: "+url+"\n") {
		n.t.Errorf("config does not say %s at %s:\n%s", engine, url, config)
	}
}

func config(engine, url string) string {
	return "currentProfile: production\nprofiles:\n  production:\n    containerEngine: " + engine +
		"\n    containerEngineUrl: " + url + "\n    logLevel: DEBUG\n"
}

func TestInstallKeepsContainerEngine(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		receipt string // engine in the receipt, empty on a new node
		args    []string
		engine  string
		url     string
	}{
		{"upgrade with docker", config("docker", dockerURL), "docker", []string{"--upgrade"}, "docker", dockerURL},
		{"upgrade with podman", config("podman", podmanURL), "podman", []string{"--upgrade"}, "podman", podmanURL},
		{"upgrade with edgelet", config("edgelet", edgeletURL), "edgelet", []string{"--upgrade"}, "edgelet", edgeletURL},
		{"custom URL", config("docker", customURL), "docker", []string{"--upgrade"}, "docker", customURL},
		{"custom URL with the flag", config("docker", customURL), "docker", []string{"--upgrade", "--container-engine=docker"}, "docker", customURL},
		{"engine changed after the install", config("docker", dockerURL), "edgelet", []string{"--upgrade"}, "docker", dockerURL},
		{"no config", "", "podman", []string{"--upgrade"}, "podman", ""},
		{"flag changes the engine", config("docker", customURL), "docker", []string{"--upgrade", "--container-engine=edgelet"}, "edgelet", edgeletURL},
		{"install again without uninstall", config("docker", customURL), "docker", nil, "docker", customURL},
		{"new node", "", "", nil, "edgelet", edgeletURL},
		{"new node with docker", "", "", []string{"--container-engine=docker"}, "docker", dockerURL},
		{"new node with an old config", config("docker", dockerURL), "", nil, "edgelet", edgeletURL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(t, tt.config, tt.receipt)
			n.expect(n.run(tt.args...), tt.engine, tt.url)
		})
	}
}

// The stop must fit the engine that runs, not an old receipt.
func TestStopUsesEngineInUse(t *testing.T) {
	for _, args := range [][]string{{"--upgrade"}, nil} {
		n := newNode(t, config("edgelet", edgeletURL), "docker")
		out := n.run(append(args, "--container-engine=podman")...)
		if !strings.Contains(out, "stop engines: edgelet to podman\n") {
			t.Errorf("wrong engines:\n%s", out)
		}
	}
}

// An upgrade that is run again must not lose the way back.
func TestRepeatedUpgradeKeepsRollbackPoint(t *testing.T) {
	for _, failed := range []bool{false, true} {
		n := newNode(t, config("edgelet", edgeletURL), "edgelet")
		receipt := "installed_version=v1\ncontainer_engine=edgelet\nbinary_sha256=cba06b5736faf67e54b07b561eae94395e774c517a7d910a54369e1263ccfbd4\n" // "old"
		n.write("var/backups/edgelet/install-receipt", receipt)
		n.run("--upgrade")
		if failed { // the first run ended after it replaced the binary
			n.write("var/backups/edgelet/install-receipt", receipt)
		}
		n.run("--upgrade")
		n.run("--rollback")
		if got := n.read("usr/local/bin/edgelet"); got != "old" {
			t.Errorf("failed first run %v: rollback installed %q", failed, got)
		}
	}
}

func TestInstallReadsActiveProfile(t *testing.T) {
	for name, cfg := range map[string]string{
		"long name":       "currentProfile: production\nprofiles:\n    default:\n        containerEngine: edgelet\n    production:\n        containerEngine: docker\n",
		"short name":      "currentProfile: \"prod\" # active\nprofiles:\n  production:\n    # containerEngine: podman\n    containerEngine: 'docker'\n  development:\n    containerEngine: podman\n",
		"name last":       "profiles:\r\n  default:\r\n    containerEngine: podman\r\n  production:\r\n    containerEngine: docker\r\ncurrentProfile: production\r\n",
		"unknown name":    "currentProfile: other\nprofiles:\n  default:\n    containerEngine: docker\n",
		"missing profile": "currentProfile: production\nprofiles:\n  default:\n    containerEngine: docker\n",
		"no name":         "profiles:\n  default:\n    containerEngine: docker\n  production:\n    containerEngine: podman\n",
	} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, cfg, "edgelet")
			if out := n.run("--upgrade"); !strings.Contains(out, "unit engine: docker\n") {
				t.Errorf("engine is not docker:\n%s", out)
			}
			if got := n.read("etc/edgelet/config.yaml"); got != cfg {
				t.Errorf("config changed:\n%s", got)
			}
		})
	}
}

func TestInstallUsesDefaultOfEmptyProfile(t *testing.T) {
	const cfg = "currentProfile: development\nprofiles:\n    development: {}\n    production:\n        containerEngine: docker\n"
	n := newNode(t, cfg, "docker")
	if out := n.run("--upgrade"); !strings.Contains(out, "unit engine: edgelet\n") {
		t.Errorf("engine is not edgelet:\n%s", out)
	}
	if got := n.read("etc/edgelet/config.yaml"); got != cfg {
		t.Errorf("config changed:\n%s", got)
	}
}

func TestRollbackRestoresContainerEngine(t *testing.T) {
	// The receipt is older than the change to docker.
	n := newNode(t, config("docker", customURL), "edgelet")
	n.expect(n.run("--upgrade", "--container-engine=podman"), "podman", podmanURL)
	n.expect(n.run("--rollback"), "docker", customURL)

	// An earlier script recorded the engine from the old receipt.
	n.expect(n.run("--upgrade", "--container-engine=podman"), "podman", podmanURL)
	previous := n.read("var/backups/edgelet/previous-release")
	n.write("var/backups/edgelet/previous-release", strings.ReplaceAll(previous, "previous_container_engine=docker", "previous_container_engine=edgelet"))
	n.expect(n.run("--rollback"), "docker", customURL)

	// With --force-config the configuration stays, so the engine does too.
	n.expect(n.run("--upgrade", "--container-engine=podman"), "podman", podmanURL)
	n.expect(n.run("--rollback", "--force-config"), "podman", podmanURL)
}

// With docker and podman, v1.1.5 and earlier start whatever data/current
// points to. The script removes the link if it belongs to another version.
func TestRuntimeOfOtherVersionIsDropped(t *testing.T) {
	for _, tt := range []struct {
		name, engine, url, hash string
		args                    []string
		kept                    bool
	}{
		{"rollback, docker", "docker", dockerURL, "old", []string{"--rollback"}, false},
		{"rollback, podman", "podman", podmanURL, "old", []string{"--rollback"}, false},
		{"rollback, same runtime", "docker", dockerURL, "new", []string{"--rollback"}, true},
		{"upgrade to an older version", "docker", dockerURL, "old", []string{"--upgrade"}, false},
		{"install over another version", "docker", dockerURL, "old", nil, false},
		{"install the same version", "docker", dockerURL, "new", nil, true},
		{"binary without a runtime", "docker", dockerURL, "", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(t, config(tt.engine, tt.url), tt.engine)
			n.expect(n.run("--upgrade"), tt.engine, tt.url)

			// Use a binary that names its runtime.
			binary := "#!/bin/sh\necho '  embed hash: " + tt.hash + "'\n"
			n.write("var/backups/edgelet/cache/edgelet-v1-linux-"+runtime.GOARCH, binary)
			n.write("new-binary", binary)
			for _, name := range []string{"edgelet", "containerd-shim-runc-v2", "aux/xtables-legacy-multi", "ip", "busybox"} {
				n.write("data/data/new/bin/"+name, "\x7fELF")
			}
			if err := os.Chmod(filepath.Join(n.dir, "data/data/new/bin/edgelet"), 0o700); err != nil { // #nosec G302 -- the script checks the mode
				t.Fatal(err)
			}
			if err := os.Symlink("xtables-legacy-multi", filepath.Join(n.dir, "data/data/new/bin/aux/iptables")); err != nil {
				t.Fatal(err)
			}
			current := filepath.Join(n.dir, "data/data/current")
			if err := os.Symlink("new", current); err != nil {
				t.Fatal(err)
			}
			t.Setenv("EDGELET_DATA_DIR", filepath.Join(n.dir, "data"))
			n.expect(n.run(tt.args...), tt.engine, tt.url)
			if _, err := os.Lstat(current); (err == nil) != tt.kept {
				t.Fatalf("link kept = %v, want %v", err == nil, tt.kept)
			}
		})
	}
}
