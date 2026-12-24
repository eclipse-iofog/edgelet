//go:build linux

package containerd

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

func TestStopUnknownContainersKeepsKnownOnes(t *testing.T) {
	root := "429 388 0:48 / / rw,relatime - overlay overlay rw,lowerdir=" + edgeletSnapshots + "/3/fs\n"
	useFakeProc(t, []string{"known"}, []fakeProcess{
		{pid: 100, parent: 1, cgroup: "0::/k8s.io/known\n", mountinfo: root},
		{pid: 200, parent: 1, cgroup: "0::/k8s.io/left-behind\n", mountinfo: root},
	})
	prevSignal := signalPID
	t.Cleanup(func() { signalPID = prevSignal })
	var signaled []int
	signalPID = func(pid int, _ syscall.Signal) error {
		signaled = append(signaled, pid)
		return os.RemoveAll(filepath.Join(containerProcRoot, "200"))
	}
	if err := stopUnknownContainers(time.Second); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(signaled, []int{200}) {
		t.Fatalf("signaled %v, want only the container without a task directory", signaled)
	}
}

func TestHostRebooted(t *testing.T) {
	state, id := t.TempDir(), filepath.Join(t.TempDir(), "boot_id")
	prev := kernelBootIDPath
	kernelBootIDPath = id
	t.Cleanup(func() { kernelBootIDPath = prev })
	boot := func(value string) {
		if err := os.WriteFile(id, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	boot("one")
	if hostRebooted(state) {
		t.Fatal("an unknown last boot must keep the containers")
	}
	if err := recordBoot(state); err != nil {
		t.Fatal(err)
	}
	if hostRebooted(state) {
		t.Fatal("same boot")
	}
	boot("two")
	if !hostRebooted(state) {
		t.Fatal("expected a reboot")
	}
}

func TestEmbeddedContainerdPID(t *testing.T) {
	prev := findContainerdChildPIDsForReap
	t.Cleanup(func() { findContainerdChildPIDsForReap = prev })
	findContainerdChildPIDsForReap = func() ([]int, error) { return []int{200}, nil }
	for parent, want := range map[string]int{
		"/usr/local/bin/edgelet\x00runtime-bootstrap\x00":         200,
		"/var/lib/edgelet/data/current/bin/edgelet\x00daemon\x00": 200,
		"/sbin/init\x00": 0,
		"/usr/local/bin/edgelet\x00runtime\x00reap-orphans\x00--force\x00": 0,
	} {
		useFakeProc(t, nil, []fakeProcess{{pid: 100, parent: 1, cmdline: parent}, {pid: 200, parent: 100}})
		if got, err := EmbeddedContainerdPID(); err != nil || got != want {
			t.Errorf("parent %q: pid %d, %v, want %d", parent, got, err, want)
		}
	}
}
