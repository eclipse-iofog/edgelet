package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/eclipse-iofog/edgelet-kube/internal/cleanup"
)

func writeSysctl(t *testing.T, sys, name, value string) {
	t.Helper()
	path := filepath.Join(sys, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareKernelLoadsModuleAndSetsValues(t *testing.T) {
	sys := t.TempDir()
	writeSysctl(t, sys, ipForward, "0\n")
	loads := 0
	load := func(context.Context, string) error {
		loads++
		writeSysctl(t, sys, bridgeCall, "0\n")
		return nil
	}
	var log bytes.Buffer
	if err := prepareKernel(t.Context(), sys, Config{Log: &log}, load); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ipForward, bridgeCall} {
		body, err := os.ReadFile(filepath.Join(sys, name))
		if err != nil || string(body) != "1\n" {
			t.Fatalf("%s is %q, %v", name, body, err)
		}
	}
	if !strings.Contains(log.String(), "net.ipv4.ip_forward=1") {
		t.Fatalf("log %q", log.String())
	}
	log.Reset()
	if err := prepareKernel(t.Context(), sys, Config{Log: &log}, load); err != nil {
		t.Fatal(err)
	}
	if loads != 1 || log.Len() != 0 {
		t.Fatalf("second run: %d loads, log %q", loads, log.String())
	}
}

func TestPrepareKernelFiltersIPv6(t *testing.T) {
	for name, test := range map[string]struct {
		filter, hasIPv6 bool
		want            string
	}{
		"on":                {filter: true, hasIPv6: true, want: "1\n"},
		"off":               {hasIPv6: true, want: "0\n"},
		"host without IPv6": {filter: true, want: "0\n"},
	} {
		t.Run(name, func(t *testing.T) {
			sys := t.TempDir()
			for _, key := range []string{ipForward, bridgeCall, bridgeCallIPv6} {
				writeSysctl(t, sys, key, "0\n")
			}
			if test.hasIPv6 {
				writeSysctl(t, sys, ipv6+"/conf/all/forwarding", "0\n")
			}
			if err := prepareKernel(t.Context(), sys, Config{FilterIPv6: test.filter, Log: &bytes.Buffer{}}, nil); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(sys, bridgeCallIPv6))
			if err != nil || string(body) != test.want {
				t.Fatalf("%s is %q, %v", bridgeCallIPv6, body, err)
			}
		})
	}
}

func TestPrepareKernelNamesModule(t *testing.T) {
	sys := t.TempDir()
	writeSysctl(t, sys, ipForward, "0\n")
	cause := errors.New("no such module")
	err := prepareKernel(t.Context(), sys, Config{Log: &bytes.Buffer{}}, func(context.Context, string) error { return cause })
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), bridgeModule) {
		t.Fatalf("error %v", err)
	}
}

func TestModprobeUsesBundledOne(t *testing.T) {
	good, bad := t.TempDir(), t.TempDir()
	mark := filepath.Join(good, "called")
	for dir, body := range map[string]string{good: "echo \"$1\" > " + mark, bad: "exit 1"} {
		if err := os.WriteFile(filepath.Join(dir, "modprobe"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- test program
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bad)
	if err := modprobe(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/sbin/modprobe"); err == nil {
		t.Skip("this host has its own modprobe")
	}
	body, err := os.ReadFile(mark) // #nosec G304 -- test file
	if err != nil || strings.TrimSpace(string(body)) != bridgeModule {
		t.Fatalf("bundled modprobe got %q, %v", body, err)
	}
}

func TestTopMount(t *testing.T) {
	const private = "22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n"
	const shared = "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n"
	const other = "23 22 0:5 / /dev rw shared:2 - devtmpfs dev rw\n"
	for name, test := range map[string]struct {
		info            string
		mounted, shared bool
	}{
		"none":           {other, false, false},
		"private":        {private + other, true, false},
		"shared":         {shared + other, true, true},
		"private on top": {shared + private, true, false},
		"slave":          {"22 1 8:1 / / rw master:1 - ext4 shared:x rw\n", true, false},
	} {
		if mounted, shared := topMount(test.info, "/"); mounted != test.mounted || shared != test.shared {
			t.Errorf("%s: mounted %v, shared %v", name, mounted, shared)
		}
	}
}

func mountsBelow(t *testing.T, dir string) []string {
	t.Helper()
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		t.Fatal(err)
	}
	return cleanup.MountsBelow(string(info), dir)
}

// sharedRun is a shared mount, as /run is on a host.
func sharedRun(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	run, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", run, "tmpfs", 0, ""); err != nil {
		t.Skipf("mount: %v", err)
	}
	t.Cleanup(func() {
		for _, point := range mountsBelow(t, run) {
			_ = unix.Unmount(point, unix.MNT_DETACH)
		}
	})
	if err := unix.Mount("", run, "", unix.MS_SHARED, ""); err != nil {
		t.Fatal(err)
	}
	return run
}

// addNamespace mounts a network namespace the way containerd does.
func addNamespace(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "cni-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("/proc/self/ns/net", path, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	return path
}

// ipNetnsAdd makes the mounts of "ip netns add" from iproute2 7.0.
func ipNetnsAdd(t *testing.T, dir string) {
	t.Helper()
	if unix.Mount("", dir, "none", unix.MS_SHARED|unix.MS_REC, "") == nil {
		return
	}
	for _, step := range []struct {
		source string
		flags  uintptr
	}{{dir, unix.MS_BIND | unix.MS_REC}, {"", unix.MS_PRIVATE | unix.MS_REC}, {"", unix.MS_SHARED | unix.MS_REC}} {
		if err := unix.Mount(step.source, dir, "none", step.flags, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func removeNamespace(path string) error {
	if err := unix.Unmount(path, unix.MNT_DETACH); err != nil {
		return err
	}
	return os.Remove(path)
}

func TestNamespacesCanBeRemovedAfterIPNetnsAdd(t *testing.T) {
	for name, prepare := range map[string]bool{"prepared": true, "not prepared": false} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(sharedRun(t), "netns")
			if prepare {
				// A second start changes nothing.
				for range 2 {
					if err := shareNamespaces(dir, io.Discard); err != nil {
						t.Fatal(err)
					}
				}
				if points := mountsBelow(t, dir); len(points) != 1 {
					t.Fatalf("mounts %v", points)
				}
			}
			path := addNamespace(t, dir)
			ipNetnsAdd(t, dir)
			if err := removeNamespace(path); (err == nil) != prepare {
				t.Fatalf("remove the namespace: %v", err)
			}
		})
	}
}

func TestShareNamespacesHidesNone(t *testing.T) {
	dir := filepath.Join(sharedRun(t), "netns")
	path := addNamespace(t, dir)
	if err := shareNamespaces(dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if points := mountsBelow(t, dir); len(points) != 1 || points[0] != path {
		t.Fatalf("mounts %v", points)
	}
	if err := removeNamespace(path); err != nil {
		t.Fatal(err)
	}
	// No pod is left, so the next start can mount.
	if err := shareNamespaces(dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if points := mountsBelow(t, dir); len(points) != 1 || points[0] != dir {
		t.Fatalf("mounts %v", points)
	}
}
