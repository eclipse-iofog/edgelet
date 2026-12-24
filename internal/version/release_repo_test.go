package version

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLatestReleaseUsesDownloadRepo(t *testing.T) {
	const line = "GITHUB_REPO=\"${EDGELET_GITHUB_REPO:-publisher/edgelet}\"\n"
	tests := []struct {
		name   string
		script string // empty: no script on the node
		env    string
		want   string
	}{
		{"address in the script", "#!/bin/sh\n" + line + "echo\n" + line, "", "publisher/edgelet"},
		{"plain address in the script", "GITHUB_REPO=publisher/edgelet\n", "", "publisher/edgelet"},
		{"environment wins", line, "other/edgelet", "other/edgelet"},
		{"script of this version", string(edgelet.InstallScript), "", defaultGitHubRepo},
		{"no address in the script", "#!/bin/sh\n", "", defaultGitHubRepo},
		{"not a repository name", "GITHUB_REPO=\"$(reboot)\"\n", "", defaultGitHubRepo},
		{"no script", "", "", defaultGitHubRepo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("EDGELET_GITHUB_REPO", tt.env)
			path := filepath.Join(t.TempDir(), "install.sh")
			if tt.script != "" {
				if err := os.WriteFile(path, []byte(tt.script), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var asked string
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				asked = r.URL.Path
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"tag_name":"v9.9.9"}`)),
				}, nil
			})}
			rm := NewReleaseManager(WithPaths(path, "", "", ""), WithHTTPClient(client))
			if _, err := rm.GetCandidateVersion(nil); err != nil {
				t.Fatal(err)
			}
			if want := "/repos/" + tt.want + "/releases/latest"; asked != want {
				t.Fatalf("asked %s, want %s", asked, want)
			}
		})
	}
}
