package cleanup

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIsShimOnlyOurs(t *testing.T) {
	const socket = "/run/edgelet-kube/containerd.sock"
	for line, want := range map[string]bool{
		"/data/bin/containerd-shim-runc-v2\x00-namespace\x00k8s.io\x00-id\x00a\x00-address\x00" + socket + "\x00":               true,
		"/usr/bin/containerd-shim-runc-v2\x00-namespace\x00moby\x00-id\x00a\x00-address\x00/run/containerd/containerd.sock\x00": false,
		"/bin/sh\x00-address\x00" + socket + "\x00": false,
		"": false,
	} {
		if got := isShim(line, socket); got != want {
			t.Errorf("%q: %v", line, got)
		}
	}
}

func TestMountsBelow(t *testing.T) {
	const info = `22 1 8:1 / / rw - ext4 a rw
30 22 0:5 / /run/edgelet-kube-other rw - tmpfs a rw
31 22 0:5 / /run/edgelet-kube/a rw - overlay a rw
32 31 0:5 / /run/edgelet-kube/a/with\040space rw - proc a rw
`
	want := []string{"/run/edgelet-kube/a/with space", "/run/edgelet-kube/a"}
	if got := mountsBelow(info, "/run/edgelet-kube"); !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestReadTasks(t *testing.T) {
	state := t.TempDir()
	write := func(id, name, body string) {
		dir := filepath.Join(state, taskDir, "k8s.io", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("pod", "config.json", `{"annotations":{"io.kubernetes.cri.sandbox-log-directory":"/var/log/pods/a"},"linux":{"namespaces":[{"type":"pid"},{"type":"network","path":"/var/run/netns/cni-1"}]}}`)
	write("app", "config.json", `{"linux":{"namespaces":[{"type":"network","path":"/proc/42/ns/net"}]}}`)
	write(".hidden", "config.json", "{}")
	want := []Task{{id: "app"}, {id: "pod", netns: "/var/run/netns/cni-1", logs: "/var/log/pods/a"}}
	if got := ReadTasks(state); !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestAttachmentsOnlyOurs(t *testing.T) {
	_, pods, err := net.ParseCIDR("10.42.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "results"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"bridge-a-eth0":       `{"containerId":"a","networkName":"bridge","netns":"/var/run/netns/cni-1","result":{"ips":[{"address":"10.42.0.7/24"}]}}`,
		"bridge-b-eth0":       `{"containerId":"b","networkName":"bridge","netns":"/proc/1/ns/net","result":{"ips":[{"address":"10.42.0.8/24"}]}}`,
		"bridge-other-eth0":   `{"containerId":"other","networkName":"bridge","netns":"/var/run/netns/cni-2","result":{"ips":[{"address":"10.88.0.7/16"}]}}`,
		"bridge-broken-eth0":  `{`,
		"cni-loopback-a-lo":   `{"containerId":"a","networkName":"cni-loopback","netns":"/var/run/netns/cni-1"}`,
		"another-c-interface": `{"containerId":"c","networkName":"another","result":{"ips":[{"address":"10.42.0.9/24"}]}}`,
	} {
		if err := os.WriteFile(filepath.Join(root, "results", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := []Task{{id: "a", netns: "/var/run/netns/cni-1"}, {id: "b"}}
	if got := attachments(root, pods); !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestRemoveAddresses(t *testing.T) {
	_, pods, err := net.ParseCIDR("10.42.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	for address, kept := range map[string]bool{"10.42.0.5": false, "10.88.0.5": true} {
		root := filepath.Join(t.TempDir(), "cni")
		list := filepath.Join(root, "networks", "bridge")
		if err := os.MkdirAll(list, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{address, "last_reserved_ip.0", "lock"} {
			if err := os.WriteFile(filepath.Join(list, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		removeAddresses(root, pods)
		removeEmpty(root)
		if _, err := os.Stat(filepath.Join(list, address)); (err == nil) != kept {
			t.Errorf("%s: %v", address, err)
		}
		if _, err := os.Stat(root); (err == nil) != kept {
			t.Errorf("%s: directory: %v", address, err)
		}
	}
}

func TestFindProcesses(t *testing.T) {
	self := findProcesses("cmdline", func(body string) bool { return strings.HasPrefix(body, os.Args[0]+"\x00") })
	if !slices.Contains(self, os.Getpid()) {
		t.Fatalf("this process is not in %v", self)
	}
	if got := processesIn([]string{"no-container-has-this-id"}); len(got) > 0 {
		t.Fatalf("found %v", got)
	}
}

func TestRemoveDeadSocketKeepsLiveOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubelet.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	removeDeadSocket(t.Context(), path)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a socket in use is gone: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	removeDeadSocket(t.Context(), path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("left behind: %v", err)
	}
}

// The kernel lists a mount below the real directory, not below the link.
func TestUnmountBelowLink(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	volume := filepath.Join(root, "disk", "volume")
	if err := os.MkdirAll(volume, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "disk"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", volume, "tmpfs", 0, ""); err != nil {
		t.Skipf("mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(volume, unix.MNT_DETACH) })
	if err := unmountBelow(filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	if left := mountsBelow(string(info), root); len(left) != 0 {
		t.Fatalf("still mounted: %v", left)
	}
	if err := unmountBelow(filepath.Join(root, "missing")); err != nil {
		t.Fatal(err)
	}
}
