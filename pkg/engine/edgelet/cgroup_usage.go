//go:build linux

package edgelet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/containerd/containerd/api/services/tasks/v1"
	"github.com/containerd/errdefs/pkg/errgrpc"
)

var (
	usageCgroupRoot = "/sys/fs/cgroup"
	usageProcRoot   = "/proc"
)

var errNoContainerCgroup = errors.New("cgroup of the container not found")

// usageFiles are the kernel files with the CPU and memory use of a container.
// They stay the same while the container exists, also when it starts again.
type usageFiles struct {
	memory string
	cpu    string
	// unified is set for cgroup v2, where cpu is cpu.stat.
	unified bool
}

// cgroupUsage reads the CPU time in microseconds and the memory in bytes of a
// running container from its cgroup. These are the files that a shim reads for a
// metrics request, but without a request to containerd and to the shim each time.
// Only the first read of a container asks containerd for its process.
func (e *Engine) cgroupUsage(ctx context.Context, containerID string) (cpuUsec, memory int64, err error) {
	if files, ok := e.store.usageFiles(containerID); ok {
		if cpuUsec, memory, err = files.read(); err == nil {
			return cpuUsec, memory, nil
		}
		e.store.setUsageFiles(containerID, nil)
	}
	resp, err := e.client.TaskService().Get(ctx, &tasks.GetRequest{ContainerID: containerID})
	if err != nil {
		return 0, 0, errgrpc.ToNative(err)
	}
	files, err := findUsageFiles(containerID, resp.GetProcess().GetPid())
	if err != nil {
		return 0, 0, err
	}
	if cpuUsec, memory, err = files.read(); err != nil {
		return 0, 0, err
	}
	e.store.setUsageFiles(containerID, &files)
	return cpuUsec, memory, nil
}

// findUsageFiles finds the files through the cgroup of the first process of the
// container.
func findUsageFiles(containerID string, pid uint32) (usageFiles, error) {
	if pid == 0 {
		return usageFiles{}, errNoContainerCgroup
	}
	data, err := os.ReadFile(filepath.Join(usageProcRoot, strconv.FormatUint(uint64(pid), 10), "cgroup"))
	if err != nil {
		return usageFiles{}, fmt.Errorf("read cgroup of %s: %w", containerID, err)
	}
	_, err = os.Stat(filepath.Join(usageCgroupRoot, "cgroup.controllers"))
	unified := err == nil

	var memoryDir, cpuDir string
	for line := range strings.Lines(string(data)) {
		// hierarchy:controllers:path
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) != 3 {
			continue
		}
		path := containerCgroupPath(fields[2], containerID)
		if path == "" {
			continue
		}
		if unified {
			if fields[1] == "" {
				memoryDir = filepath.Join(usageCgroupRoot, path)
				cpuDir = memoryDir
			}
			continue
		}
		controllers := strings.Split(fields[1], ",")
		if slices.Contains(controllers, "memory") {
			memoryDir = filepath.Join(usageCgroupRoot, "memory", path)
		}
		if slices.Contains(controllers, "cpuacct") {
			cpuDir = filepath.Join(usageCgroupRoot, "cpuacct", path)
		}
	}
	if memoryDir == "" || cpuDir == "" {
		return usageFiles{}, errNoContainerCgroup
	}
	if unified {
		return usageFiles{
			memory:  filepath.Join(memoryDir, "memory.current"),
			cpu:     filepath.Join(cpuDir, "cpu.stat"),
			unified: true,
		}, nil
	}
	return usageFiles{
		memory: filepath.Join(memoryDir, "memory.usage_in_bytes"),
		cpu:    filepath.Join(cpuDir, "cpuacct.usage"),
	}, nil
}

// containerCgroupPath cuts a cgroup path after the cgroup of the container. The
// container can have moved its first process to a cgroup below that. It returns
// "" when the path does not belong to the container.
func containerCgroupPath(path, containerID string) string {
	if containerID == "" {
		return ""
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if part == containerID || part == "cri-containerd-"+containerID+".scope" {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}

func (f usageFiles) read() (cpuUsec, memory int64, err error) {
	if memory, err = readUsageNumber(f.memory); err != nil {
		return 0, 0, err
	}
	if !f.unified {
		nanoseconds, err := readUsageNumber(f.cpu)
		return nanoseconds / 1000, memory, err
	}
	data, err := os.ReadFile(f.cpu)
	if err != nil {
		return 0, 0, err
	}
	for line := range bytes.Lines(data) {
		if value, ok := bytes.CutPrefix(line, []byte("usage_usec ")); ok {
			cpuUsec, err = parseUsageNumber(value)
			return cpuUsec, memory, err
		}
	}
	return 0, 0, fmt.Errorf("no usage_usec in %s", f.cpu)
}

func readUsageNumber(path string) (int64, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- fixed file names in the cgroup of a container
	if err != nil {
		return 0, err
	}
	return parseUsageNumber(data)
}

func parseUsageNumber(data []byte) (int64, error) {
	value, err := strconv.ParseUint(string(bytes.TrimSpace(data)), 10, 64)
	return clampUint64ToInt64(value), err
}
