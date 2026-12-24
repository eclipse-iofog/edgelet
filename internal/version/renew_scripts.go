package version

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// repoLine is the download address in install.sh. Each publisher sets its own.
var repoLine = regexp.MustCompile(`(?m)^GITHUB_REPO=.*$`)

// RenewInstallScripts replaces the install scripts on the node with those of
// the running version. Upgrades from the Controller run the script on the
// node, which can't replace itself. The download address is kept. A script
// that is not on the node is not created.
func RenewInstallScripts(install, uninstall []byte) error {
	return renewScripts(filepath.Dir(defaultInstallScript), install, uninstall)
}

func renewScripts(dir string, install, uninstall []byte) error {
	return errors.Join(
		renewScript(filepath.Join(dir, "install.sh"), install),
		renewScript(filepath.Join(dir, "uninstall.sh"), uninstall),
	)
}

func renewScript(path string, content []byte) error {
	current, err := os.ReadFile(path) // #nosec G304 -- fixed script path
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if repo := repoLine.Find(current); repo != nil {
		content = repoLine.ReplaceAllLiteral(content, repo)
	}
	if len(content) == 0 || bytes.Equal(current, content) {
		return nil
	}
	// Rename a new file into place: a shell may still be running the old one.
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(content)
	if err == nil {
		err = tmp.Chmod(0o755)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	return os.Rename(tmp.Name(), path)
}
