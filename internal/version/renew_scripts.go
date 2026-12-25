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

// repoName is an owner and a repository name. Nothing in it is special to a
// shell.
var repoName = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

// repoFile holds the download address on nodes whose install.sh has no
// GITHUB_REPO line.
const repoFile = "flavor.env"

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
	if repoLine.Match(content) {
		repo := repoLine.Find(current)
		if repo == nil {
			if repo, err = repoLineFromFile(filepath.Join(filepath.Dir(path), repoFile)); err != nil {
				return fmt.Errorf("keep %s: %w", path, err)
			}
		}
		if repo != nil {
			content = repoLine.ReplaceAllLiteral(content, repo)
		}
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

// repoLineFromFile returns the GITHUB_REPO line for the address in a key=value
// file, or nil when the file or the key is missing. The file is only read,
// never run, and its value ends up in a script that runs as root, so a value
// that is not a repository name is an error.
func repoLineFromFile(path string) ([]byte, error) {
	kv, err := readKVFile(path)
	if err != nil {
		return nil, err
	}
	repo := kv["EDGELET_GITHUB_REPO"]
	if repo == "" {
		return nil, nil
	}
	if !repoName.MatchString(repo) {
		return nil, fmt.Errorf("invalid EDGELET_GITHUB_REPO in %s", path)
	}
	return []byte(`GITHUB_REPO="${EDGELET_GITHUB_REPO:-` + repo + `}"`), nil
}
