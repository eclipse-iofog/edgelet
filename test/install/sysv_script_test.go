//go:build linux

package install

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
)

// The script for SysV and BusyBox init starts the daemon again after a crash,
// and a stop ends it for good.
func TestSysvScript(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile("../../packaging/init/sysvinit/edgelet.init")
	if err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer(
		"/usr/local/bin/edgelet", dir+"/bin/edgelet",
		"/usr/libexec/edgelet/edgelet-shutdown", dir+"/shutdown",
		"/var/log/edgelet", dir,
		"/var/run", dir,
		"/var/lock/subsys", dir,
		"RESTART_WAIT=2", "RESTART_WAIT=0",
	).Replace(string(data))
	for name, body := range map[string]string{
		"init.d/edgelet": script,
		"bin/edgelet":    "#!/bin/sh\n[ \"$1\" = daemon ] || exit 0\ntrap 'exit 0' TERM\nwhile :; do sleep 0.1; done\n",
		// The API of the daemon does not answer, so the script has to signal it.
		"shutdown": "#!/bin/sh\nexit 1\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil { // #nosec G306 -- the scripts must be executable
			t.Fatal(err)
		}
	}
	run := func(arg string) error {
		return exec.Command(filepath.Join(dir, "init.d/edgelet"), arg).Run() // #nosec G204 -- fixed script and arguments
	}
	daemon := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "edgelet-daemon.pid"))
		if err != nil {
			return 0
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return pid
	}
	waitRunning := func(old int) int {
		t.Helper()
		for range 100 {
			if pid := daemon(); pid > 1 && pid != old && run("status") == nil {
				return pid
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("the daemon does not run")
		return 0
	}
	t.Cleanup(func() { _ = run("stop") })

	if err := run("start"); err != nil {
		t.Fatal(err)
	}
	first := waitRunning(0)
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	second := waitRunning(first)
	if err := run("stop"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	// A process that nobody has waited for has no command line.
	if line, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", second)); err == nil && len(line) > 0 {
		t.Error("the daemon still runs after a stop")
	}
	if err := run("status"); err == nil {
		t.Error("status says running after a stop")
	}
}
