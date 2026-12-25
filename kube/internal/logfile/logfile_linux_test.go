package logfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openAppend(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func TestRotateKeepsLinesAndLimitsFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	writer := openAppend(t, path)
	reader, err := os.OpenFile(path, os.O_RDWR, 0) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	var tee bytes.Buffer
	keep := &keeper{path: path, file: reader, tee: &tee, maxSize: 20, maxFiles: 3}
	var all strings.Builder
	for _, name := range []string{"a", "b", "c", "d"} {
		line := strings.Repeat(name, 24) + "\n"
		all.WriteString(line)
		if _, err := writer.WriteString(line); err != nil {
			t.Fatal(err)
		}
		keep.copyNew()
		if err := keep.rotate(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writer.WriteString("last\n"); err != nil {
		t.Fatal(err)
	}
	keep.copyNew()
	if err := keep.rotate(); err != nil {
		t.Fatal(err)
	}
	all.WriteString("last\n")
	// The writer keeps its open file, so the new line starts the emptied file.
	for name, want := range map[string]string{"": "last\n", ".1": strings.Repeat("d", 24) + "\n", ".2": strings.Repeat("c", 24) + "\n"} {
		body, err := os.ReadFile(path + name) // #nosec G304 -- test file
		if err != nil || string(body) != want {
			t.Errorf("file %q is %q, %v", name, body, err)
		}
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Errorf("a fourth file exists: %v", err)
	}
	if tee.String() != all.String() {
		t.Errorf("copy is %q", tee.String())
	}
}

func TestAppendedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.log")
	if got := appendedFile(openAppend(t, path)); got != path {
		t.Errorf("append: %q", got)
	}
	plain, err := os.Create(filepath.Join(dir, "plain")) // #nosec G304 -- test file
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Close() }()
	if got := appendedFile(plain); got != "" {
		t.Errorf("no append: %q", got)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = read.Close(), write.Close() }()
	if got := appendedFile(write); got != "" {
		t.Errorf("pipe: %q", got)
	}
}
