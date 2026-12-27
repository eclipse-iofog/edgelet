package fieldagent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
)

// A deploy of an agent sets the config change flag also when nothing has changed. The
// Controller answers with its default time zone when the deploy names none.
func TestRepeatedDeployKeepsTimeZone(t *testing.T) {
	tests := []struct {
		name         string
		line         string // time zone in config.yaml
		onController string
		wantBefore   string
		wantAfter    string
	}{
		{name: "not set", onController: "Etc/UTC", wantBefore: "Etc/UTC", wantAfter: "Etc/UTC"},
		{name: "empty", line: `    timeZone: ""`, onController: "Etc/UTC", wantBefore: "Etc/UTC", wantAfter: "Etc/UTC"},
		{name: "set in the deploy", line: `    timeZone: "Europe/Berlin"`, onController: "Europe/Berlin", wantBefore: "Europe/Berlin", wantAfter: "Europe/Berlin"},
		{name: "changed on the Controller", onController: "Asia/Tokyo", wantBefore: "Etc/UTC", wantAfter: "Asia/Tokyo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fa, ctl := newConfigSyncAgent(t, 10, false)
			url, uuid, key := fa.config.ControllerURL, fa.config.IOFogUUID, fa.config.PrivateKey

			path := filepath.Join(t.TempDir(), "config.yaml")
			content := "currentProfile: default\nprofiles:\n  default:\n    statusFrequency: \"10\"\n" + tt.line + "\n"
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := config.LoadConfig(path); err != nil {
				t.Fatalf("load config: %v", err)
			}
			fa.config.ControllerURL, fa.config.IOFogUUID, fa.config.PrivateKey = url, uuid, key

			if fa.config.TimeZone != tt.wantBefore {
				t.Fatalf("time zone before the deploy = %q, want %q", fa.config.TimeZone, tt.wantBefore)
			}
			envBefore := workloadmeta.BuildEnv(workloadmeta.BuildInput{TimeZone: fa.config.TimeZone})

			for deploy := 1; deploy <= 2; deploy++ {
				ctl.mu.Lock()
				ctl.config["timeZone"] = tt.onController
				ctl.pending = true
				ctl.mu.Unlock()
				pollChanges(t, fa)
				if ctl.pending {
					t.Fatalf("deploy %d: the change flag was not cleared", deploy)
				}
				if fa.config.TimeZone != tt.wantAfter {
					t.Fatalf("time zone after deploy %d = %q, want %q", deploy, fa.config.TimeZone, tt.wantAfter)
				}
			}

			// A container is replaced when its environment changes.
			envAfter := workloadmeta.BuildEnv(workloadmeta.BuildInput{TimeZone: fa.config.TimeZone})
			if same := slices.Equal(envBefore, envAfter); same != (tt.wantBefore == tt.wantAfter) {
				t.Fatalf("environment before %v, after %v", envBefore, envAfter)
			}
		})
	}
}
