package hf

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/modelpull"
	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
)

// stagingSourceFile names what the files in a staging directory were downloaded from.
const stagingSourceFile = ".edgelet-source"

// stagingSource identifies one download: the same files of the same commit.
func stagingSource(baseURL string, class RepoClass, repo, commit string, files []string) string {
	sum := sha256.Sum256([]byte(strings.Join(append([]string{baseURL, string(class), repo, commit}, files...), "\n")))
	return hex.EncodeToString(sum[:])
}

// openStaging prepares dir for a download from source. Files that an interrupted
// download from the same source left are kept. Any other content is removed: a file
// of another commit can have the same size.
func openStaging(dir, source string) error {
	marker := filepath.Join(dir, stagingSourceFile)
	raw, err := os.ReadFile(marker) // #nosec G304 -- fixed name in the model staging directory
	if err == nil && string(raw) == source {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("reset content directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- staging content dir must be traversable
		return fmt.Errorf("create content directory: %w", err)
	}
	if err := fsutil.WriteFile(marker, []byte(source), 0o644); err != nil { // #nosec G306 -- holds only a fingerprint
		return fmt.Errorf("record download source: %w", err)
	}
	return nil
}

// closeStaging removes the marker, so that it does not become model content.
func closeStaging(dir string) error {
	if err := os.Remove(filepath.Join(dir, stagingSourceFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove download source: %w", err)
	}
	return nil
}

// stagedBytes returns how much of files is already in dir.
func stagedBytes(dir string, files []string, sizes map[string]int64) int64 {
	var total int64
	for _, name := range files {
		dest, err := safeJoin(dir, name)
		if err != nil {
			continue
		}
		size, err := existingSize(dest)
		if err != nil || size != sizes[name] {
			size, err = existingSize(dest + modelpull.IncompleteExt)
		}
		if err == nil && size <= sizes[name] {
			total += size
		}
	}
	return total
}
