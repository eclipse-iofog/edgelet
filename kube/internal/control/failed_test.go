package control

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
)

func TestFailedNamesAnEndedComponent(t *testing.T) {
	untilStop := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for _, tc := range []struct {
		name string
		task bool
		run  func(context.Context) error
		want string
	}{
		{"error", false, func(context.Context) error { return errors.New("swap is on") }, "part: swap is on"},
		{"no error", false, func(context.Context) error { return nil }, "part: ended without an error"},
		{"panic", false, func(context.Context) error { panic("broken") }, "part: panic: broken"},
		{"stop", false, untilStop, ""},
		{"finished task", true, func(context.Context) error { return nil }, ""},
		{"failed task", true, func(context.Context) error { return errors.New("not applied") }, ""},
		{"panic in a task", true, func(context.Context) error { panic("broken") }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rt := &Runtime{cancel: cancel, stopAPI: func() {}, failed: make(chan error, components)}
			launch := rt.launch
			if tc.task {
				launch = rt.launchTask
			}
			launch(ctx, "part", tc.run)
			if tc.want == "" {
				if tc.task {
					// A stop would hide what the task reports.
					rt.clients.Wait()
				}
				rt.Stop()
				select {
				case err := <-rt.Failed():
					t.Fatalf("reported %v", err)
				default:
				}
				return
			}
			select {
			case err := <-rt.Failed():
				if err.Error() != tc.want {
					t.Fatalf("reported %q, want %q", err, tc.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the end was not reported")
			}
			rt.Stop()
			if got := rt.active(); len(got) != 0 {
				t.Fatalf("active %v", got)
			}
		})
	}
}

func TestKubeletStartsWithSwap(t *testing.T) {
	srv := config.Defaults()
	srv.NodeName = "node-a"
	srv.NodeIP = "192.0.2.10"
	srv.DataDir = t.TempDir()
	certs := certPaths{KubeletKubeconfig: filepath.Join(srv.DataDir, "kubelet.kubeconfig")}
	for _, tc := range []struct {
		name  string
		extra []string
		want  bool
	}{
		{"default", nil, false},
		{"setting", []string{"fail-swap-on=true"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The host of the test can still have cgroup v1.
			srv.KubeletArg = append([]string{"fail-cgroupv1=false"}, tc.extra...)
			args, err := kubeletArgs(srv, cgroup.Systemd, srv.NodeIP, certs, filepath.Join(srv.DataDir, "net.d"), filepath.Join(srv.DataDir, "bin"))
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := loadKubelet(args)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.FailSwapOn != tc.want {
				t.Fatalf("fail-swap-on %v, want %v", loaded.FailSwapOn, tc.want)
			}
			// An empty value is NoSwap, so containers get no swap.
			if loaded.MemorySwap.SwapBehavior != "" {
				t.Fatalf("swap behavior %q", loaded.MemorySwap.SwapBehavior)
			}
		})
	}
}

// A kubelet that ends after the start was dropped without a line in the log,
// and the node stayed NotReady.
func TestKubeletEndsAfterStart(t *testing.T) {
	// The API processes can be started once in a process.
	if os.Getenv("EDGELET_KUBE_KUBELET_ENDS") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKubeletEndsAfterStart$", "-test.count=1", "-test.timeout=4m")
		cmd.Env = append(os.Environ(), "EDGELET_KUBE_KUBELET_ENDS=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !strings.Contains(string(out), "error: kubelet ended, so the server stops: swap is on") {
			t.Fatalf("the log does not name the cause\n%s", out)
		}
		return
	}
	end := make(chan struct{})
	orig := startKubelet
	startKubelet = func(context.Context, []string, func()) error {
		<-end
		return errors.New("swap is on")
	}
	t.Cleanup(func() { startKubelet = orig })
	srv := config.Defaults()
	rt := bootServer(t, &srv)
	select {
	case err := <-rt.Failed():
		t.Fatalf("reported %v before kubelet ended", err)
	default:
	}
	close(end)
	select {
	case err := <-rt.Failed():
		if err.Error() != "kubelet: swap is on" {
			t.Fatalf("reported %q", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the end of kubelet was not reported")
	}
	rt.Stop()
	select {
	case err := <-rt.Failed():
		t.Fatalf("the stop was reported as a failure: %v", err)
	default:
	}
}
