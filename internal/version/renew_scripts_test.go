package version

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRenewScripts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "install.sh")
	old := "#!/bin/sh\nGITHUB_REPO=\"${EDGELET_GITHUB_REPO:-publisher/edgelet}\"\necho old\n"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	running, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = running.Close() }()

	install := "#!/bin/sh\nGITHUB_REPO=default\necho new\nGITHUB_REPO=default\n"
	if err := renewScripts(dir, []byte(install), []byte("uninstall")); err != nil {
		t.Fatal(err)
	}

	line := "GITHUB_REPO=\"${EDGELET_GITHUB_REPO:-publisher/edgelet}\"\n"
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "#!/bin/sh\n" + line + "echo new\n" + line; string(got) != want {
		t.Fatalf("script = %q, want %q", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", info.Mode())
	}
	// A shell that runs the old script keeps reading the old file.
	still := make([]byte, len(old))
	if _, err := running.Read(still); err != nil || string(still) != old {
		t.Fatalf("open script changed: %q, %v", still, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "uninstall.sh")); !os.IsNotExist(err) {
		t.Fatalf("a missing script must not be created: %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("files left: %v, %v", entries, err)
	}
}

func TestRenewScriptsDownloadAddress(t *testing.T) {
	const (
		noLine = "#!/bin/sh\n. lib/binary.sh\n"
		line   = "GITHUB_REPO=\"${EDGELET_GITHUB_REPO:-publisher/edgelet}\"\n"
		other  = "GITHUB_REPO=\"${EDGELET_GITHUB_REPO:-other/edgelet}\"\n"
		def    = "GITHUB_REPO=default\n"
	)
	tests := []struct {
		name    string
		current string
		file    string
		want    string // the line in the new script, empty if the old script stays
	}{
		{"address only in the file", noLine, "EDGELET_GITHUB_REPO=publisher/edgelet\n", line},
		{"line in the script wins", other, "EDGELET_GITHUB_REPO=publisher/edgelet\n", other},
		{"no line and no file", noLine, "", def},
		{"file without the key", noLine, "# comment\nOTHER=a/b\n", def},
		{"command in the file", noLine, "EDGELET_GITHUB_REPO=a/$(reboot)\n", ""},
		{"closing brace in the file", noLine, "EDGELET_GITHUB_REPO=a/b}\";reboot;\"\n", ""},
		{"not a repository name", noLine, "EDGELET_GITHUB_REPO=publisher\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "install.sh")
			if err := os.WriteFile(path, []byte(tt.current), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.file != "" {
				if err := os.WriteFile(filepath.Join(dir, "flavor.env"), []byte(tt.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// The second pass is the next start: the address stays.
			for range 2 {
				err := renewScripts(dir, []byte("new\n"+def+"copy\n"+def), nil)
				if (err != nil) != (tt.want == "") {
					t.Fatalf("err = %v", err)
				}
				want := "new\n" + tt.want + "copy\n" + tt.want
				if tt.want == "" {
					want = tt.current
				}
				got, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Fatalf("script = %q, want %q", got, want)
				}
			}
		})
	}
}
