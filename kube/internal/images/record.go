package images

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
)

// importsFile records the archives already imported. The leading dot keeps the
// images directory empty for the check that decides between import and pull.
const importsFile = ".imported.json"

// imports maps an archive file name to its last import.
type imports map[string]archiveRecord

type archiveRecord struct {
	Size int64 `json:"size"`
	// Modified is the archive modification time in Unix nanoseconds.
	Modified int64 `json:"modified"`
	// Images maps each imported name to its digest.
	Images map[string]string `json:"images"`
}

func (a archiveRecord) unchanged(info fs.FileInfo) bool {
	return a.Size == info.Size() && a.Modified == info.ModTime().UnixNano()
}

// readImports returns an empty record when the file is missing or unreadable.
// The archives are then imported again.
func readImports(dir string) imports {
	out := imports{}
	body, err := os.ReadFile(filepath.Join(dir, importsFile)) // #nosec G304 -- fixed name in the images directory
	if err != nil {
		return out
	}
	if err := json.Unmarshal(body, &out); err != nil || out == nil {
		return imports{}
	}
	return out
}

func (i imports) write(dir string) error {
	body, err := json.Marshal(i)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, importsFile)
	if err := os.WriteFile(path+".tmp", body, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
