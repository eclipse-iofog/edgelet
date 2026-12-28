//go:build linux

package containerd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/constants"
)

const runtimeV2TaskDirName = "io.containerd.runtime.v2.task"

var (
	// containerStopGraceCap is the time containers get to end after SIGTERM.
	containerStopGraceCap = 10 * time.Second
	// containerStopForceCap is the time to wait for containers after SIGKILL.
	containerStopForceCap = 5 * time.Second
)

// containerProcess is a live process in the cgroup of an Edgelet container.
type containerProcess struct {
	pid         int
	parent      int
	containerID string
	// sandbox is set for the process that holds the namespaces of a pod.
	sandbox bool
}

var (
	containerProcRoot           = "/proc"
	containerTaskRoot           = filepath.Join(constants.EdgeletContainerdStateDir, runtimeV2TaskDirName)
	findContainerProcesses      = findContainerProcessesFromProc
	containerStopPollInterval   = 100 * time.Millisecond
	containerStopSelfPID        = os.Getpid
	containerSnapshotPathMarker = "dir=" + constants.EdgeletContainerdRootDir + "/"
)

// stopContainers ends the processes of Edgelet containers. A container keeps
// running when its shim is killed, and the next containerd does not know it, so
// Edgelet would start a second copy. Containers must therefore end before their
// shims do. Call it only for containers that no running containerd controls.
//
// With a containerID only that container is stopped.
func stopContainers(containerID string, budget time.Duration) error {
	return stopMatchingContainers(containerID, budget, func(containerProcess) bool { return true })
}

// StopContainerProcesses ends what still runs of one container. When its shim is
// killed, containerd reports the container as exited although its processes go
// on. Call it only after containerd has stopped the container or lost it.
func StopContainerProcesses(containerID string) error {
	if containerID == "" {
		return nil
	}
	return stopContainers(containerID, DefaultShimReapBudgetCap)
}

// stopUnknownContainers ends containers that have no task directory. The next
// containerd cannot take them over. Edgelet up to v1.1.5 left such containers.
func stopUnknownContainers(budget time.Duration) error {
	known := taskContainerIDs()
	return stopMatchingContainers("", budget, func(p containerProcess) bool { return !known[p.containerID] })
}

func stopMatchingContainers(containerID string, budget time.Duration, match func(containerProcess) bool) error {
	procs, err := findContainerProcesses(containerID)
	procs = slices.DeleteFunc(procs, func(p containerProcess) bool { return !match(p) })
	if err != nil {
		return fmt.Errorf("discover container processes: %w", err)
	}
	if len(procs) == 0 {
		return nil
	}
	shimReapLogger.Warnf("Stopping %d process(es) of containers that containerd does not control", len(procs))

	// Signal only the main process, it ends the others. The stop signal of the
	// image is known to containerd only, so every container gets SIGTERM.
	for _, pid := range mainContainerPIDs(procs) {
		signalContainerProcess(pid, syscall.SIGTERM)
	}
	grace := min(containerStopGraceCap, budget/3)
	procs, err = waitForContainerProcesses(containerID, grace, func(p containerProcess) bool { return !p.sandbox && match(p) }, nil)
	if err != nil {
		return err
	}
	if len(procs) > 0 {
		shimReapLogger.Warnf("Killing %d container process(es) still running after %s", len(procs), grace)
	}

	// Kill on every pass: a process can start another one between two passes.
	force := max(min(containerStopForceCap, budget/3), containerStopPollInterval)
	procs, err = waitForContainerProcesses(containerID, force, match, func(pid int) {
		signalContainerProcess(pid, syscall.SIGKILL)
	})
	if err != nil {
		return err
	}
	if len(procs) > 0 {
		return containersRunningError(procs)
	}
	return nil
}

func containersRunningError(procs []containerProcess) error {
	pids := make([]int, 0, len(procs))
	for _, p := range procs {
		pids = append(pids, p.pid)
	}
	return fmt.Errorf("managed runtime processes still running after reap attempts: containers=%v", pids)
}

// waitForContainerProcesses waits until no process matches and returns those
// that are left. onPending is called for every match on every pass.
func waitForContainerProcesses(containerID string, timeout time.Duration, match func(containerProcess) bool, onPending func(int)) ([]containerProcess, error) {
	deadline := time.Now().Add(timeout)
	for {
		procs, err := findContainerProcesses(containerID)
		if err != nil {
			return nil, fmt.Errorf("discover container processes: %w", err)
		}
		pending := slices.DeleteFunc(procs, func(p containerProcess) bool { return !match(p) })
		if len(pending) == 0 {
			return nil, nil
		}
		if onPending != nil {
			for _, p := range pending {
				onPending(p.pid)
			}
		}
		if time.Now().After(deadline) {
			return pending, nil
		}
		time.Sleep(containerStopPollInterval)
	}
}

func signalContainerProcess(pid int, sig syscall.Signal) {
	if err := signalPID(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		shimReapLogger.Warnf("Failed to signal container pid %d with %v: %v", pid, sig, err)
	}
}

// mainContainerPIDs returns the processes that were not started by another
// process of the same container. Sandboxes are left out: they keep the network
// up while the containers of the pod shut down.
func mainContainerPIDs(procs []containerProcess) []int {
	owner := make(map[int]string, len(procs))
	for _, p := range procs {
		owner[p.pid] = p.containerID
	}
	pids := make([]int, 0, len(procs))
	for _, p := range procs {
		if !p.sandbox && owner[p.parent] != p.containerID {
			pids = append(pids, p.pid)
		}
	}
	return pids
}

// findContainerProcessesFromProc lists the live processes of Edgelet
// containers. A container belongs to Edgelet when it has a task directory in
// the state directory of the embedded containerd, or when its root filesystem
// is a snapshot of that containerd. The second check finds containers whose
// task directory was removed while they were running.
func findContainerProcessesFromProc(containerID string) ([]containerProcess, error) {
	entries, err := os.ReadDir(containerProcRoot)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", containerProcRoot, err)
	}
	owned := taskContainerIDs()
	self := cgroupPaths(readProcFile(containerStopSelfPID(), "cgroup"))

	var procs []containerProcess
	for _, entry := range entries {
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil || pid <= 1 {
			continue
		}
		id := containerIDFromCgroup(readProcFile(pid, "cgroup"), self)
		if id == "" || (containerID != "" && id != containerID) {
			continue
		}
		parent, alive := processParent(readProcFile(pid, "stat"))
		if !alive {
			continue
		}
		if !owned[id] && hasEdgeletRootFilesystem(readProcFile(pid, "mountinfo")) {
			owned[id] = true
		}
		procs = append(procs, containerProcess{
			pid:         pid,
			parent:      parent,
			containerID: id,
			sandbox:     bytes.Equal(readProcFile(pid, "cmdline"), []byte("/pause\x00")),
		})
	}
	return slices.DeleteFunc(procs, func(p containerProcess) bool { return !owned[p.containerID] }), nil
}

func readProcFile(pid int, name string) []byte {
	// A process can end at any time. It then has no content.
	data, _ := os.ReadFile(filepath.Join(containerProcRoot, strconv.Itoa(pid), name)) // #nosec G304 -- fixed file names under /proc
	return data
}

func taskContainerIDs() map[string]bool {
	ids := make(map[string]bool)
	dirs, _ := filepath.Glob(filepath.Join(containerTaskRoot, "*", "*"))
	for _, dir := range dirs {
		ids[filepath.Base(dir)] = true
	}
	return ids
}

// cgroupPaths returns the paths in a /proc/<pid>/cgroup file.
func cgroupPaths(data []byte) []string {
	var paths []string
	for line := range strings.Lines(string(data)) {
		// hierarchy:controllers:path
		if fields := strings.SplitN(strings.TrimSpace(line), ":", 3); len(fields) == 3 {
			paths = append(paths, fields[2])
		}
	}
	return paths
}

// containerIDFromCgroup returns the container ID in a /proc/<pid>/cgroup file.
// Containers of the embedded containerd run in /<namespace>/<container ID>, or
// in cri-containerd-<container ID>.scope when an operator sets SystemdCgroup,
// and can have cgroups of their own below that.
//
// self holds the cgroup paths of Edgelet, which can itself run in a container.
// That container is not returned, and neither are those that belong to an
// Edgelet in another container.
func containerIDFromCgroup(data []byte, self []string) string {
	aboveSelf := func(path string) bool {
		return slices.ContainsFunc(self, func(s string) bool { return s == path || strings.HasPrefix(s, path+"/") })
	}
	for _, path := range cgroupPaths(data) {
		parts := strings.Split(path, "/")
		for i := 1; i < len(parts); i++ {
			parent := i
			id, scope := strings.CutPrefix(parts[i], "cri-containerd-")
			if scope {
				id, scope = strings.CutSuffix(id, ".scope")
			}
			if !scope {
				if parts[i-1] != constants.EdgeletContainerdNamespace {
					continue
				}
				id, parent = parts[i], i-1
			}
			base := strings.Join(parts[:parent], "/")
			if id == "" || (base != "" && !aboveSelf(base)) || aboveSelf(strings.Join(parts[:i+1], "/")) {
				continue
			}
			return id
		}
	}
	return ""
}

// processParent reads the parent from a /proc/<pid>/stat file. Zombies count as
// not alive: they run no code and only wait for their parent.
func processParent(stat []byte) (parent int, alive bool) {
	// The command name is in parentheses and can contain spaces.
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, false
	}
	const stateField, parentField, threadsField = 0, 1, 17
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) <= threadsField {
		return 0, false
	}
	if state := fields[stateField]; state == "Z" || state == "X" {
		// The main thread can end before the others do.
		if threads, err := strconv.Atoi(fields[threadsField]); err != nil || threads < 2 {
			return 0, false
		}
	}
	parent, err := strconv.Atoi(fields[parentField])
	return parent, err == nil
}

// hasEdgeletRootFilesystem reports whether the root mount in a
// /proc/<pid>/mountinfo file is a snapshot of the embedded containerd.
func hasEdgeletRootFilesystem(mountinfo []byte) bool {
	for line := range strings.Lines(string(mountinfo)) {
		fields := strings.Fields(line)
		if len(fields) > 5 && fields[4] == "/" && strings.Contains(line, containerSnapshotPathMarker) {
			return true
		}
	}
	return false
}
