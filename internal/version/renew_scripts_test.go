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
