//go:build linux

package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceLayout(t *testing.T) {
	if out, err := exec.Command("bash", "install-service-layout.sh").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A service stop leaves microservices running. A host shutdown stops them.
func TestShutdownHelperDrainsAtHostShutdown(t *testing.T) {
	for _, tt := range []struct {
		name, systemd, runlevel string
		env, args               []string
		want                    string
		marked                  bool
	}{
		{name: "service stop", systemd: "running", runlevel: "N 2", want: "shutdown"},
		{name: "host shutdown", systemd: "stopping", runlevel: "2 0", want: "shutdown --drain"},
		{name: "host shutdown on procd", systemd: "running", runlevel: "N 2", env: []string{"EDGELET_HOST_SHUTDOWN=1"}, want: "shutdown --drain"},
		{name: "request only, service stop", systemd: "running", runlevel: "N 2", args: []string{"--mark-only"}},
		{name: "request only, host shutdown", systemd: "stopping", runlevel: "2 0", args: []string{"--mark-only"}, marked: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{
				"edgelet":   `echo "$*"`,
				"systemctl": "echo " + tt.systemd,
				"runlevel":  "echo " + tt.runlevel,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- stub programs must be executable
					t.Fatal(err)
				}
			}
			cmd := exec.Command("sh", append([]string{"../../scripts/edgelet-shutdown"}, tt.args...)...)
			cmd.Env = append([]string{
				"PATH=" + dir + ":/usr/bin:/bin",
				"EDGELET_BIN=" + filepath.Join(dir, "edgelet"),
				"EDGELET_RUN_DIR=" + filepath.Join(dir, "run"),
			}, tt.env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != tt.want {
				t.Errorf("called edgelet %q, want %q", got, tt.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "run", "drain-on-stop")); (err == nil) != tt.marked {
				t.Errorf("drain requested = %v, want %v", err == nil, tt.marked)
			}
		})
	}
}
