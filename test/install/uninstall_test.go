//go:build linux

package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet"
)

// uninstallStubs replace what needs a service manager or real microservices.
// Microservices run while the file "running" exists.
const uninstallStubs = `
id() { echo 0; }
daemon_pids() { [ ! -f "$ROOT/daemon" ] || echo 1; }
pgrep() { [ -f "$ROOT/bootstrap" ]; }
start_edgelet_service() { echo "start service"; touch "$ROOT/started"; }
sleep() { :; }
[ -f "$ROOT/services" ] || remove_init_service() { echo "remove service"; }
remove_bridge() { :; }
kill() { echo "kill $1"; [ ! -f "$ROOT/killable" ] || rm -f "$ROOT/running"; }
microservice_pids() { [ ! -f "$ROOT/running" ] || echo 1; }
umount() { echo "umount $2"; [ -f "$ROOT/busy" ] || : >/proc/mounts; }
`

// engineStub is docker and podman. The containers are the lines "ID LABELS" in the
// file named after the engine. "rm" has no effect while the file "stuck" exists.
const engineStub = `#!/bin/sh
name=${0##*/}
case "$name $1 $2" in
	"docker --host unix:///var/run/docker.sock") shift 2 ;;
	docker*) exit 1 ;; # another host
	podman*) [ -z "$CONTAINER_HOST" ] || exit 1 ;;
esac
echo "$name $*" >>"$ROOT/calls"
[ -f "$ROOT/$name" ] || exit 1
case "$1" in
	ps)
		shift 2
		[ "$2" != network=edgelet ] || exec cat "$ROOT/attached"
		cp "$ROOT/$name" "$ROOT/found"
		while [ "$1" = --filter ]; do
			grep -E "[ ,]${2#label=}(=|,|\$)" "$ROOT/found" >"$ROOT/next" || :
			mv "$ROOT/next" "$ROOT/found"
			shift 2
		done
		cut -d' ' -f1 "$ROOT/found"
		;;
	rm)
		[ ! -f "$ROOT/stuck" ] || exit 1
		shift 2
		for id in "$@"; do sed -i "/^$id /d" "$ROOT/$name"; done
		;;
	network) [ "$2" != ls ] || echo net1 ;;
esac
`

// runUninstall runs uninstall.sh on a directory that it sees as the file system of a node.
func runUninstall(t *testing.T, root string, args ...string) (string, error) {
	t.Helper()
	const main = "# Nothing takes the microservices over after an uninstall"
	script := string(edgelet.UninstallScript)
	if !strings.Contains(script, main) {
		t.Fatal("uninstall.sh has no main section")
	}
	script = strings.Replace(script, main, uninstallStubs+main, 1)
	script = strings.Replace(script, `[ "$(id -u)" -eq 0 ]`, "true", 1)
	for _, path := range []string{
		"/etc/", "/run/edgelet", "/usr/share/edgelet", "/usr/libexec/edgelet",
		"/usr/local/bin/", "/var/lib/", "/var/log/", "/var/backups/", "/proc/mounts",
	} {
		script = strings.ReplaceAll(script, path, root+path)
	}
	path := filepath.Join(root, "uninstall.sh")
	writeAt(t, path, script)
	// The script must never reach the engines of the machine that runs the test.
	for _, engine := range []string{"docker", "podman"} {
		writeAt(t, filepath.Join(root, "bin", engine), engineStub)
	}
	cmd := exec.Command("sh", append([]string{path}, args...)...) // #nosec G204 -- fixed script and arguments
	cmd.Env = append(os.Environ(), "ROOT="+root, "PATH="+root+"/bin:"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func writeAt(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil { // #nosec G306 -- some of the files are programs
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestUninstallKeepsDataInUse(t *testing.T) {
	const reaps = "#!/bin/sh\n[ \"$3\" != reap-orphans ] || rm -f \"$ROOT/running\"\n"
	const failing = "#!/bin/sh\nexit 1\n"
	for _, tt := range []struct {
		name    string
		binary  string
		running bool
		mounted string // mount point below the node's directory
		busy    bool   // umount has no effect
		wantErr string
		removed bool
	}{
		{name: "nothing runs", binary: failing, removed: true},
		{name: "reaped", binary: reaps, running: true, removed: true},
		{name: "still running", binary: failing, running: true, wantErr: "microservices are still running"},
		{name: "still running, binary missing", running: true, wantErr: "microservices are still running"},
		{name: "mount below the data", binary: failing, mounted: "/var/lib/edgelet/volumes/data/db", removed: true},
		{name: "mount that stays", binary: failing, mounted: "/var/lib/edgelet/volumes/data/db", busy: true, wantErr: "is still mounted"},
		{name: "mount of another product", binary: failing, mounted: "/var/lib/edgelet-kube/data", busy: true, removed: true},
		{name: "disk for the data", binary: failing, mounted: "/var/lib/edgelet", busy: true, removed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			data := filepath.Join(root, "var/lib/edgelet/volumes/data/db/file")
			writeAt(t, data, "data")
			mounts := ""
			if tt.mounted != "" {
				mounts = "/dev/sdb1 " + root + tt.mounted + " ext4 rw 0 0\n"
			}
			writeAt(t, filepath.Join(root, "proc/mounts"), mounts)
			if tt.binary != "" {
				writeAt(t, filepath.Join(root, "usr/local/bin/edgelet"), tt.binary)
			}
			if tt.running {
				writeAt(t, filepath.Join(root, "running"), "")
			}
			if tt.busy {
				writeAt(t, filepath.Join(root, "busy"), "")
			}
			out, err := runUninstall(t, root, "--remove-data")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(out, tt.wantErr) {
					t.Errorf("err = %v, want %q in:\n%s", err, tt.wantErr, out)
				}
			} else if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if exists(data) == tt.removed {
				t.Errorf("data removed = %v, want %v\n%s", !tt.removed, tt.removed, out)
			}
			if strings.HasPrefix(tt.mounted, "/var/lib/edgelet-kube") && strings.Contains(out, "umount") {
				t.Errorf("another product lost its mount:\n%s", out)
			}
		})
	}
}

// The kernel lists mounts without symbolic links.
func TestUninstallWithLinkedDataDirectory(t *testing.T) {
	for _, busy := range []bool{false, true} {
		root := t.TempDir()
		data := filepath.Join(root, "disk/edgelet/volumes/data/db/file")
		writeAt(t, data, "data")
		writeAt(t, filepath.Join(root, "var/lib/other"), "")
		if err := os.Symlink(filepath.Join(root, "disk/edgelet"), filepath.Join(root, "var/lib/edgelet")); err != nil {
			t.Fatal(err)
		}
		writeAt(t, filepath.Join(root, "proc/mounts"), "/dev/sdb1 "+filepath.Dir(data)+" ext4 rw 0 0\n")
		if busy {
			writeAt(t, filepath.Join(root, "busy"), "")
		}
		out, err := runUninstall(t, root, "--remove-data")
		if (err != nil) != busy || exists(data) != busy || exists(filepath.Join(root, "var/lib/edgelet")) != busy {
			t.Errorf("busy = %v: err = %v, data exists = %v\n%s", busy, err, exists(data), out)
		}
	}
}

// Up to v1.2.0-rc.1, containerd runs in its own service. A drain needs its socket.
func TestUninstallKeepsSocketOfContainerdService(t *testing.T) {
	for _, bootstrap := range []bool{true, false} {
		root := t.TempDir()
		socket := filepath.Join(root, "run/edgelet/containerd.sock")
		writeAt(t, socket, "")
		writeAt(t, filepath.Join(root, "proc/mounts"), "")
		writeAt(t, filepath.Join(root, "running"), "")
		writeAt(t, filepath.Join(root, "usr/local/bin/edgelet"), "#!/bin/sh\nrm -f \"$ROOT/running\"\n")
		if bootstrap {
			writeAt(t, filepath.Join(root, "bootstrap"), "")
		}
		if out, err := runUninstall(t, root); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if exists(socket) != bootstrap || exists(filepath.Join(root, "started")) == bootstrap {
			t.Errorf("containerd service = %v: socket kept = %v, service started = %v",
				bootstrap, exists(socket), exists(filepath.Join(root, "started")))
		}
	}
}

// Edgelet v1.1.5 has no "reap-orphans --force".
func TestUninstallStopsMicroservicesOfOldVersion(t *testing.T) {
	for _, tt := range []struct {
		name   string
		file   string
		signal bool
		done   bool
	}{
		{"microservices end", "killable", true, true},
		{"microservices do not end", "", true, false},
		{"containerd still runs", "bootstrap", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			data := filepath.Join(root, "var/lib/edgelet/file")
			for _, name := range []string{"proc/mounts", "running", "var/lib/edgelet/file"} {
				writeAt(t, filepath.Join(root, name), "")
			}
			writeAt(t, filepath.Join(root, "usr/local/bin/edgelet"), "#!/bin/sh\nexit 1\n")
			if tt.file != "" {
				writeAt(t, filepath.Join(root, tt.file), "")
			}
			out, err := runUninstall(t, root, "--remove-data")
			if strings.Contains(out, "kill -TERM") != tt.signal {
				t.Errorf("signal sent = %v, want %v\n%s", !tt.signal, tt.signal, out)
			}
			if (err == nil) != tt.done || exists(data) == tt.done {
				t.Errorf("err = %v, data exists = %v\n%s", err, exists(data), out)
			}
		})
	}
}

// A process can end while the script reads the process list.
func TestMicroservicePids(t *testing.T) {
	const shim = "/bin/containerd-shim-runc-v2\x00-address\x00/run/edgelet/containerd.sock\x00"
	root := t.TempDir()
	writeAt(t, filepath.Join(root, "proc/1/cmdline"), shim)
	if err := os.Mkdir(filepath.Join(root, "proc/2"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(root, "proc/3/cmdline"), shim)
	writeAt(t, filepath.Join(root, "proc/4/cmdline"), "/bin/sh\x00-c\x00"+shim)

	_, functions, _ := strings.Cut(string(edgelet.UninstallScript), "# ASSEMBLE:SERVICE_BEGIN")
	functions, _, found := strings.Cut(functions, "# ASSEMBLE:SERVICE_END")
	if !found {
		t.Fatal("uninstall.sh has no service functions")
	}
	script := "set -e\n" + strings.ReplaceAll(functions, "/proc/", root+"/proc/") + "\nmicroservice_pids\n"
	out, err := exec.Command("sh", "-c", script).Output() // #nosec G204 -- fixed script
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(out)); strings.Join(got, " ") != "1 3" {
		t.Errorf("processes = %q, want 1 and 3", got)
	}
}

// An earlier installer can have left the service files of another init system.
// The daemon belongs to one of them.
func TestUninstallStopsEveryService(t *testing.T) {
	for _, owner := range []string{"etc/init.d/edgelet", "etc/init.d/S99edgelet", "nothing"} {
		t.Run(filepath.Base(owner), func(t *testing.T) {
			root := t.TempDir()
			data := filepath.Join(root, "var/lib/edgelet/file")
			for _, name := range []string{"services", "daemon", "proc/mounts", "var/lib/edgelet/file", "etc/systemd/system/edgelet.service"} {
				writeAt(t, filepath.Join(root, name), "")
			}
			for _, name := range []string{"bin/systemctl", "bin/update-rc.d", "bin/chkconfig", "etc/init.d/edgelet", "etc/init.d/S99edgelet"} {
				body := "#!/bin/sh\n"
				if name == owner {
					body += "rm -f \"$ROOT/daemon\"\n"
				}
				writeAt(t, filepath.Join(root, name), body)
			}
			out, err := runUninstall(t, root, "--remove-data")
			if owner == "nothing" {
				if err == nil || !strings.Contains(out, "Edgelet is still running") || !exists(data) {
					t.Errorf("err = %v, data kept = %v\n%s", err, exists(data), out)
				}
				return
			}
			if err != nil || exists(data) {
				t.Errorf("err = %v, data kept = %v\n%s", err, exists(data), out)
			}
			for _, name := range []string{"etc/init.d/edgelet", "etc/init.d/S99edgelet", "etc/systemd/system/edgelet.service"} {
				if exists(filepath.Join(root, name)) {
					t.Errorf("%s is left", name)
				}
			}
		})
	}
}

// Docker and Podman keep running when Edgelet stops, and so do its microservices.
func TestUninstallRemovesMicroservicesOfHostEngine(t *testing.T) {
	const managed = "app.kubernetes.io/managed-by=edgelet"
	const containers = "ms1 " + managed + ",edgelet.iofog.org/microservice-uid=1\n" +
		"ms2 edgelet.iofog.org/microservice-uid=2," + managed + "\n"
	const others = "other name=web\nother2 " + managed + "\n"
	t.Setenv("CONTAINER_HOST", "ssh://other-host")
	for _, engine := range []string{"docker", "podman"} {
		for _, stuck := range []bool{false, true} {
			t.Run(engine+" stuck="+strconv.FormatBool(stuck), func(t *testing.T) {
				root := t.TempDir()
				data := filepath.Join(root, "var/lib/edgelet/volumes/data/db/file")
				writeAt(t, data, "data")
				writeAt(t, filepath.Join(root, "proc/mounts"), "")
				writeAt(t, filepath.Join(root, engine), containers+others)
				writeAt(t, filepath.Join(root, "attached"), "")
				if stuck {
					writeAt(t, filepath.Join(root, "stuck"), "")
				}
				out, err := runUninstall(t, root, "--remove-data")
				if (err != nil) != stuck || exists(data) != stuck {
					t.Errorf("err = %v, data kept = %v\n%s", err, exists(data), out)
				}
				left, _ := os.ReadFile(filepath.Join(root, engine)) // #nosec G304 -- file of the test
				if !stuck && string(left) != others {
					t.Errorf("containers left:\n%s", left)
				}
				calls, _ := os.ReadFile(filepath.Join(root, "calls")) // #nosec G304 -- file of the test
				for _, call := range []string{" stop ms1 ms2\n", " rm -f ms1 ms2\n"} {
					if !strings.Contains(string(calls), engine+call) {
						t.Errorf("no call %q in:\n%s", call, calls)
					}
				}
				if strings.Contains(string(calls), engine+" network rm net1") == stuck {
					t.Errorf("network calls:\n%s", calls)
				}
			})
		}
	}
}

// Docker also removes a network that only a stopped container uses.
func TestUninstallKeepsNetworkInUse(t *testing.T) {
	root := t.TempDir()
	writeAt(t, filepath.Join(root, "proc/mounts"), "")
	writeAt(t, filepath.Join(root, "docker"), "other name=web\n")
	writeAt(t, filepath.Join(root, "attached"), "other\n")
	out, err := runUninstall(t, root)
	calls, _ := os.ReadFile(filepath.Join(root, "calls")) // #nosec G304 -- file of the test
	if err != nil || strings.Contains(string(calls), "network rm") || !strings.Contains(out, "podman does not answer") {
		t.Errorf("err = %v\n%s\n%s", err, out, calls)
	}
}
