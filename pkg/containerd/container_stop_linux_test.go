//go:build linux

package containerd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/constants"
)

// TestMain keeps the tests away from containers of an Edgelet on this machine.
func TestMain(m *testing.M) {
	findContainerProcesses = func(string) ([]containerProcess, error) { return nil, nil }
	m.Run()
}

const (
	overlayRootLine  = "429 388 0:48 / / rw,relatime - overlay overlay rw,lowerdir=%[1]s/3/fs,upperdir=%[1]s/4/fs,workdir=%[1]s/4/work\n"
	edgeletSnapshots = constants.EdgeletContainerdRootDir + "/io.containerd.snapshotter.v1.overlayfs/snapshots"
	otherSnapshots   = "/var/lib/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots"
)

type fakeProcess struct {
	pid, parent int
	threads     int
	state       string
	cgroup      string
	cmdline     string
	mountinfo   string
}

// useFakeProc makes the finder read a process table and task directories from
// the test instead of the ones of this machine.
func useFakeProc(t *testing.T, taskIDs []string, procs []fakeProcess) {
	t.Helper()
	root, tasks := t.TempDir(), t.TempDir()
	prevRoot, prevTasks, prevFinder, prevSelf := containerProcRoot, containerTaskRoot, findContainerProcesses, containerStopSelfPID
	containerProcRoot, containerTaskRoot, findContainerProcesses = root, tasks, findContainerProcessesFromProc
	t.Cleanup(func() {
		containerProcRoot, containerTaskRoot, findContainerProcesses, containerStopSelfPID = prevRoot, prevTasks, prevFinder, prevSelf
	})
	for _, id := range taskIDs {
		if err := os.MkdirAll(filepath.Join(tasks, constants.EdgeletContainerdNamespace, id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range procs {
		if p.state == "" {
			p.state = "S"
		}
		writeProcFiles(t, filepath.Join(root, strconv.Itoa(p.pid)), map[string]string{
			"cgroup":    p.cgroup,
			"cmdline":   p.cmdline,
			"mountinfo": p.mountinfo,
			"stat":      fmt.Sprintf("%d (my (app) x) %s %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 %d 0 9\n", p.pid, p.state, p.parent, max(p.threads, 1)),
		})
	}
}

func writeProcFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestContainerIDFromCgroup(t *testing.T) {
	const unit = "0::/system.slice/edgelet-containerd.service/containerd\n"
	tests := []struct {
		name, self, cgroup, want string
	}{
		{"v2", unit, "0::/k8s.io/abc\n", "abc"},
		{"v1", unit, "12:pids:/k8s.io/abc\n1:name=systemd:/k8s.io/abc\n", "abc"},
		{"hybrid", unit, "1:name=systemd:/\n5:cpu,cpuacct:/k8s.io/abc\n0::/\n", "abc"},
		{"cgroup made by the container", unit, "0::/k8s.io/abc/init.scope\n", "abc"},
		{"systemd scope", unit, "0::/system.slice/cri-containerd-abc.scope\n", "abc"},
		{"shim or daemon", unit, unit, ""},
		{"other engine", unit, "0::/system.slice/docker-abc.scope\n", ""},
		{"namespace only", unit, "0::/k8s.io/\n", ""},
		{"empty", unit, "", ""},
		{"container of an Edgelet in Docker", unit, "0::/system.slice/docker-x.scope/k8s.io/abc\n", ""},
		{"container of an Edgelet in a microservice", unit, "0::/k8s.io/outer/k8s.io/abc\n", "outer"},
		{"Edgelet in Docker, own container", "4:memory:/docker/x/edgelet/agent\n", "4:memory:/docker/x/k8s.io/abc\n", "abc"},
		{"Edgelet in a container, own container", "4:memory:/k8s.io/outer/edgelet/agent\n", "4:memory:/k8s.io/outer/k8s.io/abc\n", "abc"},
		{"Edgelet in a container, itself", "0::/k8s.io/outer\n", "0::/k8s.io/outer\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := containerIDFromCgroup([]byte(tt.cgroup), cgroupPaths([]byte(tt.self))); got != tt.want {
				t.Fatalf("containerIDFromCgroup() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFindContainerProcesses(t *testing.T) {
	edgeletRoot := fmt.Sprintf(overlayRootLine, edgeletSnapshots)
	otherRoot := fmt.Sprintf(overlayRootLine, otherSnapshots)
	useFakeProc(t, []string{"known"}, []fakeProcess{
		{pid: 10, parent: 1, cgroup: "0::/k8s.io/known\n", mountinfo: "1 1 0:1 / / rw - ext4 /dev/sda rw\n"},
		{pid: 11, parent: 10, cgroup: "0::/k8s.io/known/child\n"},
		{pid: 12, parent: 1, cgroup: "0::/k8s.io/pod\n", mountinfo: edgeletRoot, cmdline: "/pause\x00"},
		// The task directory is gone, only the root filesystem names Edgelet.
		{pid: 20, parent: 1, cgroup: "0::/k8s.io/lost\n", mountinfo: edgeletRoot},
		{pid: 21, parent: 20, cgroup: "0::/k8s.io/lost\n"},
		// Containers of another containerd use the same cgroup names.
		{pid: 30, parent: 1, cgroup: "0::/k8s.io/foreign\n", mountinfo: otherRoot},
		// A process that only sees Edgelet mounts below its own root.
		{pid: 31, parent: 1, cgroup: "0::/k8s.io/foreign2\n", mountinfo: otherRoot + strings.Replace(edgeletRoot, " / / ", " / /mnt ", 1)},
		{pid: 40, parent: 1, state: "Z", cgroup: "0::/k8s.io/known\n"},
		// The main thread has ended, another one runs.
		{pid: 41, parent: 10, state: "Z", threads: 2, cgroup: "0::/k8s.io/known\n"},
		{pid: 50, parent: 1, cgroup: "0::/system.slice/edgelet.service\n", mountinfo: edgeletRoot},
		// Edgelet itself in a container.
		{pid: 60, parent: 1, cgroup: "0::/k8s.io/self\n", mountinfo: edgeletRoot},
	})
	containerStopSelfPID = func() int { return 60 }

	got, err := findContainerProcesses("")
	if err != nil {
		t.Fatal(err)
	}
	want := []containerProcess{
		{pid: 10, parent: 1, containerID: "known"},
		{pid: 11, parent: 10, containerID: "known"},
		{pid: 12, parent: 1, containerID: "pod", sandbox: true},
		{pid: 20, parent: 1, containerID: "lost"},
		{pid: 21, parent: 20, containerID: "lost"},
		{pid: 41, parent: 10, containerID: "known"},
	}
	slices.SortFunc(got, func(a, b containerProcess) int { return a.pid - b.pid })
	if !slices.Equal(got, want) {
		t.Fatalf("findContainerProcesses() = %+v, want %+v", got, want)
	}
	if pids := mainContainerPIDs(got); !slices.Equal(pids, []int{10, 20}) {
		t.Fatalf("mainContainerPIDs() = %v, want [10 20]", pids)
	}

	got, err = findContainerProcesses("lost")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].containerID != "lost" || got[1].containerID != "lost" {
		t.Fatalf("findContainerProcesses(lost) = %+v, want the two processes of that container", got)
	}
}

// startContainerProcess runs a real process that the finder sees as the main
// process of a container.
func startContainerProcess(t *testing.T, id, script string) (exited <-chan *os.ProcessState) {
	t.Helper()
	cmd := exec.Command("sh", "-c", script) // #nosec G204 -- fixed test scripts
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The script prints a line when its signal handler is in place.
	if _, err := out.Read(make([]byte, 16)); err != nil {
		t.Fatalf("wait for test process: %v", err)
	}
	pid := cmd.Process.Pid
	dir := filepath.Join(containerProcRoot, strconv.Itoa(pid))
	writeProcFiles(t, dir, map[string]string{"cgroup": "0::/k8s.io/" + id + "\n"})
	// The state comes from the kernel, so that an ended process is gone.
	if err := os.Symlink(fmt.Sprintf("/proc/%d/stat", pid), filepath.Join(dir, "stat")); err != nil {
		t.Fatal(err)
	}
	done := make(chan *os.ProcessState, 1)
	go func() {
		_ = cmd.Wait()
		done <- cmd.ProcessState
	}()
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return done
}

func waitExit(t *testing.T, exited <-chan *os.ProcessState) *os.ProcessState {
	t.Helper()
	select {
	case state := <-exited:
		return state
	case <-time.After(5 * time.Second):
		t.Fatal("container process is still running")
		return nil
	}
}

func useNoShims(t *testing.T) {
	t.Helper()
	prevShims, prevChildren, prevOrphans := findManagedShimPIDs, findContainerdChildPIDsForReap, stopOrphanedEmbeddedContainerdFn
	findManagedShimPIDs = func(string) ([]int, error) { return nil, nil }
	findContainerdChildPIDsForReap = func() ([]int, error) { return nil, nil }
	stopOrphanedEmbeddedContainerdFn = func() error { return nil }
	t.Cleanup(func() {
		findManagedShimPIDs, findContainerdChildPIDsForReap, stopOrphanedEmbeddedContainerdFn = prevShims, prevChildren, prevOrphans
	})
}

func TestReapManagedShims_StopsContainersOfDeadShims(t *testing.T) {
	useFakeProc(t, []string{"polite", "stubborn"}, nil)
	useNoShims(t)
	polite := startContainerProcess(t, "polite", `trap 'exit 7' TERM; echo ready; while :; do sleep 0.05; done`)
	stubborn := startContainerProcess(t, "stubborn", `trap '' TERM; echo ready; while :; do sleep 0.05; done`)

	if err := ReapManagedShimsUntilClear(constants.EdgeletContainerdSocket, 9*time.Second); err != nil {
		t.Fatalf("ReapManagedShimsUntilClear: %v", err)
	}
	if state := waitExit(t, polite); state.ExitCode() != 7 {
		t.Fatalf("container with a signal handler ended with %v, want its own exit after SIGTERM", state)
	}
	if state := waitExit(t, stubborn); state.String() != "signal: killed" {
		t.Fatalf("container that ignores SIGTERM ended with %v, want SIGKILL", state)
	}
}

func TestReapManagedShims_ReportsContainersThatDoNotEnd(t *testing.T) {
	useFakeProc(t, []string{"stuck"}, []fakeProcess{{pid: 4242, parent: 1, cgroup: "0::/k8s.io/stuck\n"}})
	useNoShims(t)
	prevSignal := signalPID
	signalPID = func(int, syscall.Signal) error { return nil }
	t.Cleanup(func() { signalPID = prevSignal })

	err := ReapManagedShimsForSocket(constants.EdgeletContainerdSocket, 300*time.Millisecond)
	if !isRetryableReapIncomplete(err) {
		t.Fatalf("ReapManagedShimsForSocket() = %v, want a retryable error that names the container process", err)
	}
	if !strings.Contains(err.Error(), "4242") {
		t.Fatalf("error does not name the process: %v", err)
	}
}

func TestStopContainerProcesses(t *testing.T) {
	root := fmt.Sprintf(overlayRootLine, edgeletSnapshots)
	start := func() *exec.Cmd {
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd
	}
	leftover, other := start(), start()
	useFakeProc(t, nil, []fakeProcess{
		{pid: leftover.Process.Pid, parent: 1, cgroup: "0::/k8s.io/leftover\n", mountinfo: root},
		{pid: other.Process.Pid, parent: 1, cgroup: "0::/k8s.io/other\n", mountinfo: root},
	})
	ended := make(chan struct{})
	go func() {
		_ = leftover.Wait()
		_ = os.RemoveAll(filepath.Join(containerProcRoot, strconv.Itoa(leftover.Process.Pid)))
		close(ended)
	}()

	// Without an ID, nothing may be stopped.
	if err := StopContainerProcesses(""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
		t.Fatal("a call without a container ID stopped a container")
	case <-time.After(50 * time.Millisecond):
	}

	if err := StopContainerProcesses("leftover"); err != nil {
		t.Fatal(err)
	}
	<-ended
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the process of another container was stopped: %v", err)
	}
}
