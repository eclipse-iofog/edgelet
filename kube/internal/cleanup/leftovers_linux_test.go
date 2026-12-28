package cleanup

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	containersv1 "github.com/containerd/containerd/api/services/containers/v1"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/anypb"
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
	if got := MountsBelow(info, "/run/edgelet-kube"); !slices.Equal(got, want) {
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
	if left := MountsBelow(string(info), root); len(left) != 0 {
		t.Fatalf("still mounted: %v", left)
	}
	if err := unmountBelow(filepath.Join(root, "missing")); err != nil {
		t.Fatal(err)
	}
}

func TestUnmountEmpty(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for name, used := range map[string]bool{"empty": false, "in use": true} {
		t.Run(name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := unix.Mount(dir, dir, "", unix.MS_BIND, ""); err != nil {
				t.Skipf("mount: %v", err)
			}
			t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
			if used {
				if err := os.WriteFile(filepath.Join(dir, "other"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			unmountEmpty(dir)
			info, err := os.ReadFile("/proc/self/mountinfo")
			if err != nil {
				t.Fatal(err)
			}
			if left := MountsBelow(string(info), dir); (len(left) > 0) != used {
				t.Fatalf("mounts %v", left)
			}
		})
	}
}

// iproute2 7.0 mounts the directory over itself and separates the two mounts.
func TestRemoveNamespacesAfterIPNetnsAdd(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	mount := func(source, target string, flags uintptr) {
		t.Helper()
		if err := unix.Mount(source, target, "", flags, ""); err != nil {
			t.Fatal(err)
		}
	}
	namespace := func(path string) string {
		t.Helper()
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		mount("/proc/self/ns/net", path, unix.MS_BIND)
		return path
	}
	for name, other := range map[string]bool{"only pods": false, "another namespace": true} {
		t.Run(name, func(t *testing.T) {
			run, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := unix.Mount("tmpfs", run, "tmpfs", 0, ""); err != nil {
				t.Skipf("mount: %v", err)
			}
			t.Cleanup(func() { _ = unmountBelow(run) })
			mount("", run, unix.MS_SHARED)
			dir := filepath.Join(run, "netns")
			if err := os.Mkdir(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			pods := []string{namespace(filepath.Join(dir, "cni-1")), namespace(filepath.Join(dir, "cni-2"))}
			mount(dir, dir, unix.MS_BIND|unix.MS_REC)
			mount("", dir, unix.MS_PRIVATE|unix.MS_REC)
			mount("", dir, unix.MS_SHARED|unix.MS_REC)
			if other {
				path := namespace(filepath.Join(dir, "other"))
				if err := removeNamespaces(dir, pods); err == nil || !strings.Contains(err.Error(), path) {
					t.Fatalf("error %v", err)
				}
				// The user deletes it and tries again.
				if err := removeNamespace(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := removeNamespaces(dir, pods); err != nil {
				t.Fatal(err)
			}
			if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
				t.Fatalf("left %v, %v", left, err)
			}
		})
	}
}

type fakeContainers struct {
	containersv1.ContainersClient

	err error
}

func (f fakeContainers) List(ctx context.Context, _ *containersv1.ListContainersRequest, _ ...grpc.CallOption) (*containersv1.ListContainersResponse, error) {
	if name, _ := namespaces.Namespace(ctx); name != "k8s.io" {
		return nil, errors.New("wrong namespace")
	}
	return &containersv1.ListContainersResponse{Containers: []*containersv1.Container{
		{ID: "pod", Spec: &anypb.Any{Value: []byte(`{"annotations":{"io.kubernetes.cri.sandbox-log-directory":"/var/log/pods/a"},"linux":{"namespaces":[{"type":"network","path":"/var/run/netns/cni-1"}]}}`)}},
		{ID: "app", Spec: &anypb.Any{Value: []byte(`{"linux":{"namespaces":[{"type":"network","path":"/proc/7/ns/net"}]}}`)}},
		{ID: "no spec"},
	}}, f.err
}

func TestStoredTasks(t *testing.T) {
	got, err := StoredTasks(t.Context(), fakeContainers{})
	want := []Task{{id: "pod", netns: "/var/run/netns/cni-1", logs: "/var/log/pods/a"}, {id: "app"}, {id: "no spec"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := StoredTasks(t.Context(), fakeContainers{err: errors.New("containerd is gone")}); err == nil {
		t.Fatal("no error")
	}
}
