package version

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangeVersion_UpgradeTarget(t *testing.T) {
	tests := []struct {
		name      string
		installed string
		latest    string
		semver    string // empty: the Controller named no version
		want      string // arguments of install.sh, empty: no upgrade
	}{
		{"newer release", "1.1.5", "v1.2.0", "", "--upgrade"},
		{"same release", "1.2.0", "v1.2.0", "", ""},
		{"candidate is newer than the latest release", "v1.2.0-rc.3", "v1.1.5", "", ""},
		{"release follows its candidate", "v1.2.0-rc.3", "v1.2.0", "", "--upgrade"},
		{"numbers are not compared as text", "1.9.0", "v1.10.0", "", "--upgrade"},
		{"build without a version number", "dev", "v1.2.0", "", "--upgrade"},
		{"latest by name", "v1.2.0-rc.3", "v1.1.5", "latest", ""},
		{"named older version", "v1.2.0-rc.3", "v1.1.5", "1.1.5", "--upgrade --version=v1.1.5"},
		{"named newer version", "1.1.5", "v1.1.5", "1.2.0-rc.3", "--upgrade --version=v1.2.0-rc.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			script, receipt := filepath.Join(dir, "install.sh"), filepath.Join(dir, "receipt")
			writeFile(t, script, "#!/bin/sh\n")
			writeKV(t, receipt, map[string]string{"installed_version": tt.installed})
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"tag_name":%q}`, tt.latest))),
				}, nil
			})}
			h := NewHandler(NewReleaseManager(
				WithPaths(script, receipt, "", ""),
				WithHTTPClient(client),
				WithRunningVersion(func() string { return tt.installed }),
			))
			h.isDaemonHealthy = func() bool { return true }
			got := ""
			h.startDetached = func(_ string, args ...string) error {
				got = strings.Join(args, " ")
				return nil
			}
			action := map[string]any{"command": "UPGRADE"}
			if tt.semver != "" {
				action["semver"] = tt.semver
			}

			h.isContainer = func() bool { return true }
			if ready := h.IsReadyToUpgradeWithAction(action); ready != (tt.want != "") {
				t.Errorf("ready in a container = %v", ready)
			}
			h.isContainer = func() bool { return false }
			if err := h.ChangeVersion(action); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("install.sh arguments = %q, want %q", got, tt.want)
			}
		})
	}
}
