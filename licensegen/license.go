package main

import (
	"os"
	"path/filepath"
	"strings"
)

// readSQLiteVersion reads the SQLITE_VERSION constant from the modernc.org/sqlite module.
func readSQLiteVersion(dir string) (string, error) {
	const needle = `const SQLITE_VERSION = "`
	var found string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || found != "" || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(raw)
		i := strings.Index(text, needle)
		if i < 0 {
			return nil
		}
		rest := text[i+len(needle):]
		j := strings.IndexByte(rest, '"')
		if j <= 0 {
			return nil
		}
		found = rest[:j]
		return filepath.SkipAll
	})
	if err != nil && err != filepath.SkipAll {
		return "", err
	}
	if found == "" {
		return "", os.ErrNotExist
	}
	return found, nil
}
