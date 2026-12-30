//go:build linux

package edgelet

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/containerd/containerd/api/services/tasks/v1"
	tasktypes "github.com/containerd/containerd/api/types/task"
	"github.com/containerd/containerd/v2/client"
	"google.golang.org/grpc"
)

// pidTasks gives the running tasks a process and counts metrics requests.
type pidTasks struct {
	*countingTasks
	pid     uint32
	metrics int
}

func (s *pidTasks) Get(ctx context.Context, r *tasks.GetRequest, opts ...grpc.CallOption) (*tasks.GetResponse, error) {
	resp, err := s.countingTasks.Get(ctx, r, opts...)
	if err == nil && resp.Process.Status == tasktypes.Status_RUNNING {
		resp.Process.Pid = s.pid
	}
	return resp, err
}

func (s *pidTasks) Metrics(ctx context.Context, r *tasks.MetricsRequest, opts ...grpc.CallOption) (*tasks.MetricsResponse, error) {
	s.metrics++
	return s.countingTasks.Metrics(ctx, r, opts...)
}

func clientWithTasks(t *testing.T, service tasks.TasksClient) *client.Client {
	t.Helper()
	c, err := client.New("", client.WithServices(client.WithTaskClient(service)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeUsageFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func useUsageRoots(t *testing.T) (cgroupRoot, procRoot string) {
	t.Helper()
	oldCgroup, oldProc := usageCgroupRoot, usageProcRoot
	t.Cleanup(func() { usageCgroupRoot, usageProcRoot = oldCgroup, oldProc })
	usageCgroupRoot, usageProcRoot = t.TempDir(), t.TempDir()
	return usageCgroupRoot, usageProcRoot
}

func TestCgroupUsage_Layouts(t *testing.T) {
	cases := map[string]struct {
		unified bool
		proc    string
		files   map[string]string
		wantErr bool
	}{
		"v2": {
			unified: true,
			proc:    "0::/edgelet/up\n",
			files: map[string]string{
				"edgelet/up/memory.current": "4096\n",
				"edgelet/up/cpu.stat":       "usage_usec 2500\nuser_usec 2000\nsystem_usec 500\n",
			},
		},
		"v2 systemd scope with a cgroup of the container below it": {
			unified: true,
			proc:    "0::/system.slice/cri-containerd-up.scope/init.scope\n",
			files: map[string]string{
				"system.slice/cri-containerd-up.scope/memory.current": "4096\n",
				"system.slice/cri-containerd-up.scope/cpu.stat":       "usage_usec 2500\n",
			},
		},
		"v1": {
			proc: "9:memory:/edgelet/up\n3:cpu,cpuacct:/edgelet/up\n0::/\n",
			files: map[string]string{
				"memory/edgelet/up/memory.usage_in_bytes": "4096\n",
				"cpuacct/edgelet/up/cpuacct.usage":        "2500999\n",
			},
		},
		"process of another container": {
			unified: true,
			proc:    "0::/edgelet/other\n",
			files: map[string]string{
				"edgelet/other/memory.current": "4096\n",
				"edgelet/other/cpu.stat":       "usage_usec 2500\n",
			},
			wantErr: true,
		},
		"no memory controller": {
			unified: true,
			proc:    "0::/edgelet/up\n",
			files:   map[string]string{"edgelet/up/cpu.stat": "usage_usec 2500\n"},
			wantErr: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cgroupRoot, procRoot := useUsageRoots(t)
			if tc.unified {
				writeUsageFile(t, filepath.Join(cgroupRoot, "cgroup.controllers"), "cpu memory\n")
			}
			writeUsageFile(t, filepath.Join(procRoot, "42", "cgroup"), tc.proc)
			for path, content := range tc.files {
				writeUsageFile(t, filepath.Join(cgroupRoot, path), content)
			}
			files, err := findUsageFiles("up", 42)
			var cpu, memory int64
			if err == nil {
				cpu, memory, err = files.read()
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("got cpu %d memory %d, want an error", cpu, memory)
				}
				return
			}
			if err != nil || cpu != 2500 || memory != 4096 {
				t.Fatalf("got cpu %d memory %d err %v, want 2500 and 4096", cpu, memory, err)
			}
		})
	}
}

func TestGetContainerStats_ReadsCgroup(t *testing.T) {
	cgroupRoot, procRoot := useUsageRoots(t)
	e, _, counting := newCountingEngine(t)
	service := &pidTasks{countingTasks: counting, pid: 42}
	e.client = clientWithTasks(t, service)
	memoryFile := filepath.Join(cgroupRoot, "edgelet/up/memory.current")
	writeUsageFile(t, filepath.Join(cgroupRoot, "cgroup.controllers"), "cpu memory\n")
	writeUsageFile(t, filepath.Join(procRoot, "42", "cgroup"), "0::/edgelet/up\n")
	writeUsageFile(t, memoryFile, "4096\n")
	writeUsageFile(t, filepath.Join(cgroupRoot, "edgelet/up/cpu.stat"), "usage_usec 2500\n")

	for range 3 {
		stats, err := e.GetContainerStats("up")
		if err != nil || stats.MemoryUsage != 4096 {
			t.Fatalf("got %+v, %v", stats, err)
		}
	}
	if counting.gets != 1 || service.metrics != 0 {
		t.Errorf("%d task and %d metrics requests, want 1 and 0", counting.gets, service.metrics)
	}

	// Without the cgroup, containerd answers.
	if err := os.Remove(memoryFile); err != nil {
		t.Fatal(err)
	}
	if _, err := e.GetContainerStats("up"); err != nil {
		t.Fatal(err)
	}
	if service.metrics != 1 {
		t.Errorf("%d metrics requests after the cgroup went away, want 1", service.metrics)
	}

	// The cgroup is used again when it is back, for example after a restart.
	writeUsageFile(t, memoryFile, "8192\n")
	if stats, err := e.GetContainerStats("up"); err != nil || stats.MemoryUsage != 8192 || service.metrics != 1 {
		t.Errorf("got %+v, %v and %d metrics requests", stats, err, service.metrics)
	}

	e.store.delete("up")
	if _, ok := e.store.usageFiles("up"); ok {
		t.Error("a deleted container keeps its files")
	}
}
