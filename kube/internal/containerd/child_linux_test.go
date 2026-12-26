//go:build linux && cgo

package containerd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"golang.org/x/sys/unix"
)

// parentEnv makes this binary a server that starts containerd with the
// arguments in it, prints the process id, and waits to be killed.
const parentEnv = "EDGELET_KUBE_TEST_PARENT"

func TestMain(m *testing.M) {
	if args := os.Getenv(parentEnv); args != "" && len(os.Args) == 1 {
		child, err := StartChild(strings.Fields(args), nil, nil)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_, _ = fmt.Println(child.Pid())
		time.Sleep(5 * time.Minute)
		child.Stop()
		os.Exit(1)
	}
	handled, err := MaybeRunChild(os.Args)
	if handled {
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "containerd child: %v\n", err)
			unix.Exit(1)
		}
		unix.Exit(0)
	}
	m.Run()
}

func TestChildServesCRI(t *testing.T) {
	dir := filepath.Join("/tmp", fmt.Sprintf("edgelet-kube-child-%d", os.Getpid()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	sock := filepath.Join(dir, "containerd.sock")
	logFile, err := os.Create(filepath.Join(dir, "child.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = logFile.Close()
	}()

	cmd := exec.Command(os.Args[0],
		ChildArg,
		"--address", sock,
		"--root", filepath.Join(dir, "root"),
		"--state", filepath.Join(dir, "state"),
		"--crun", filepath.Join(dir, "crun"),
		"--shim", filepath.Join(dir, "containerd-shim-runc-v2"),
		"--cni-bin-dir", filepath.Join(dir, "bin"),
		"--cni-conf-dir", filepath.Join(dir, "net.d"),
		"--cgroup-driver", "systemd",
	)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopChild(cmd)
	})

	deadline := time.Now().Add(45 * time.Second)
	var version RuntimeInfo
	for {
		version, err = RuntimeVersion(t.Context(), sock)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			logText, _ := os.ReadFile(logFile.Name())
			t.Fatalf("cri version: %v\n%s", err, logText)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if version.RuntimeName == "" && version.RuntimeVersion == "" {
		t.Fatalf("empty cri version %+v", version)
	}

	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cmdline), ChildArg) {
		t.Fatalf("cmdline %q", cmdline)
	}
	listening, err := processListens(cmd.Process.Pid, 6443)
	if err != nil {
		t.Fatal(err)
	}
	if listening {
		t.Fatal("child listens on 6443")
	}

	t.Setenv(SocketEnv, sock)
	if err := RunCtr([]string{"version"}); err != nil {
		logText, _ := os.ReadFile(logFile.Name())
		t.Fatalf("ctr: %v\n%s", err, logText)
	}
	// RunCrictl hands its arguments to crictl in os.Args.
	testArgs := os.Args
	t.Cleanup(func() { os.Args = testArgs })
	// Our socket wins over a config file and an environment for another runtime.
	config := filepath.Join(t.TempDir(), "crictl.yaml")
	if err := os.WriteFile(config, []byte("runtime-endpoint: unix:///other.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRI_CONFIG_FILE", config)
	t.Setenv("CONTAINER_RUNTIME_ENDPOINT", "unix:///other.sock")
	t.Setenv("IMAGE_SERVICE_ENDPOINT", "unix:///other.sock")
	if err := RunCrictl([]string{"images"}); err != nil {
		t.Fatalf("crictl: %v", err)
	}
	if err := RunCrictl([]string{"version"}); err != nil {
		t.Fatalf("crictl: %v", err)
	}

	body, err := os.ReadFile(filepath.Join(dir, "root", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "SystemdCgroup = true") || !strings.Contains(string(body), `default_runtime_name = "crun"`) {
		t.Fatalf("config:\n%s", body)
	}
}

func TestChildStopsWhenServerIsKilled(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ek")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	logPath := filepath.Join(dir, "child.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	childLog := func() string {
		body, _ := os.ReadFile(logPath)
		return string(body)
	}
	sock := filepath.Join(dir, "containerd.sock")
	server := exec.Command(os.Args[0])
	server.Env = append(os.Environ(), parentEnv+"="+strings.Join([]string{
		"--address", sock,
		"--root", filepath.Join(dir, "root"),
		"--state", filepath.Join(dir, "state"),
		"--cni-bin-dir", filepath.Join(dir, "bin"),
		"--cni-conf-dir", filepath.Join(dir, "net.d"),
		"--cgroup-driver", "systemd",
	}, " "))
	server.Stderr = logFile
	stdout, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill() })
	var pid int
	if _, err := fmt.Fscanln(stdout, &pid); err != nil {
		t.Fatalf("child pid: %v\n%s", err, childLog())
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(45 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if _, err = RuntimeVersion(t.Context(), sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("containerd is not ready: %v\n%s", err, childLog())
		}
	}
	if !closedOnExec(t, pid, parentFD) {
		t.Fatal("shims inherit the pipe")
	}

	if err := server.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = server.Wait()
	for deadline := time.Now().Add(2 * stopTimeout); running(pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("containerd is still running\n%s", childLog())
		}
	}
}

// running reports whether pid is a process that has not ended. A process
// that nothing has waited for yet has ended.
func running(pid int) bool {
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(body), ") ")
	return !strings.HasPrefix(rest, "Z") && !strings.HasPrefix(rest, "X")
}

func closedOnExec(t *testing.T, pid, fd int) bool {
	t.Helper()
	body, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/%d", pid, fd))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if value, ok := strings.CutPrefix(line, "flags:"); ok {
			flags, err := strconv.ParseInt(strings.TrimSpace(value), 8, 64)
			if err != nil {
				t.Fatal(err)
			}
			return flags&unix.O_CLOEXEC != 0
		}
	}
	t.Fatalf("no flags in %s", body)
	return false
}

func TestChildUsesRuntimePaths(t *testing.T) {
	for _, path := range []string{paths.ContainerdSocket, paths.ContainerdRoot, paths.ContainerdState, paths.CNIConfDir} {
		if _, err := os.Lstat(path); err == nil {
			t.Fatalf("%s already exists", path)
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	logFile, err := os.CreateTemp("", "edgelet-kube-child-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = logFile.Close()
		_ = os.Remove(logFile.Name())
	}()

	cmd := exec.Command(os.Args[0], ChildArg, "--cgroup-driver=systemd")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopChild(cmd)
		_ = os.RemoveAll(paths.ContainerdState)
		_ = os.RemoveAll(paths.ContainerdRoot)
		_ = os.RemoveAll(paths.CNIConfDir)
		removeEmpty(filepath.Dir(paths.CNIConfDir))
		removeEmpty(filepath.Dir(filepath.Dir(paths.CNIConfDir)))
		removeEmpty(filepath.Dir(paths.ContainerdRoot))
		removeEmpty(filepath.Dir(filepath.Dir(paths.ContainerdRoot)))
	})

	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(paths.ContainerdSocket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			logText, _ := os.ReadFile(logFile.Name())
			t.Fatalf("socket %s missing\n%s", paths.ContainerdSocket, logText)
		}
		time.Sleep(200 * time.Millisecond)
	}
	body, err := os.ReadFile(filepath.Join(paths.ContainerdRoot, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, want := range []string{paths.ContainerdRoot, paths.ContainerdSocket, paths.CNIConfDir, `snapshotter = "overlayfs"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("config missing %q\n%s", want, text)
		}
	}
	for _, blocked := range []string{"/opt/cni/bin", "/run/containerd/containerd.sock"} {
		if strings.Contains(text, blocked) {
			t.Fatalf("config contains %s\n%s", blocked, text)
		}
	}
}

func removeEmpty(path string) {
	_ = os.Remove(path)
}

func stopChild(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_, _ = cmd.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

func processListens(pid, port int) (bool, error) {
	inodes, err := listenInodes(port)
	if err != nil || len(inodes) == 0 {
		return false, err
	}
	entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(fmt.Sprintf("/proc/%d/fd", pid), entry.Name()))
		if err != nil || !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
			continue
		}
		inode := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
		if _, ok := inodes[inode]; ok {
			return true, nil
		}
	}
	return false, nil
}

func listenInodes(port int) (map[string]struct{}, error) {
	inodes := map[string]struct{}{}
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		body, err := os.ReadFile(name)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		lines := strings.Split(string(body), "\n")
		for _, line := range lines[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			local := fields[1]
			colon := strings.LastIndex(local, ":")
			if colon < 0 {
				continue
			}
			var got int
			if _, err := fmt.Sscanf(local[colon+1:], "%x", &got); err != nil || got != port {
				continue
			}
			inodes[fields[9]] = struct{}{}
		}
	}
	return inodes, nil
}
