package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"k8s.io/apimachinery/pkg/util/version"
)

const (
	// newSuffix marks a file of the backup that is not in its place yet.
	newSuffix = ".restore-new"
	// oldSuffix marks what was there before the restore.
	oldSuffix = ".before-restore"
	// recordSuffix marks the list of the renames of a restore that has not
	// ended. The list is beside the settings file, because the backup can name
	// another data directory than the settings that are still in place.
	recordSuffix = ".restore-record"
)

// Restore is one restore.
type Restore struct {
	// File is the backup.
	File string
	// Kubernetes is the version of this program.
	Kubernetes string
	// Place returns where the node keeps its state with the settings of the
	// backup. configFile is a copy of its settings file, which can be missing.
	Place func(configFile string) (Node, error)
	// RunDir is the directory that the server gives to Hold.
	RunDir string
	// StopPods stops all pods. It fails when the server runs.
	StopPods func(context.Context) error
	// Label gives the restored files what the security module of the host
	// needs. The restore stays in place when it can't, so it returns nothing.
	Label func(context.Context)
	// Log receives lines for the operator.
	Log io.Writer
}

// move is one path that a restore replaces.
type move struct {
	Path string `json:"path"`
	Old  string `json:"old"`
	// Place is false when the backup has nothing for this path. What is there
	// is then only set aside.
	Place bool `json:"place"`
}

// Run checks the backup, stops the pods, and puts the backup in place. Until
// the backup is known to be good and the pods have stopped, nothing changes.
func (r Restore) Run(ctx context.Context) error {
	manifest, node, err := r.check()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(r.Log, "Backup of node %s from %s, Kubernetes %s\n", manifest.Node, manifest.Created.Format("2006-01-02 15:04 MST"), manifest.Kubernetes)
	release, err := Hold(r.RunDir)
	if errors.Is(err, errHeld) {
		return fmt.Errorf("%w. Stop the service first", err)
	}
	if err != nil {
		return err
	}
	defer release()
	// A container that watches the API would wait for a revision that the
	// restored database has not reached. All of them start again with the
	// server.
	if err := r.StopPods(ctx); err != nil {
		return fmt.Errorf("stop the pods: %w", err)
	}
	// A new host has no data directory yet.
	if err := os.MkdirAll(node.DataDir, 0o700); err != nil {
		return err
	}
	unlock, err := lock(node.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	finished, err := Finish(node.ConfigFile)
	if err != nil {
		return err
	}
	if finished {
		return errors.New("an earlier restore was interrupted and is finished now. This file was not restored. To restore it, run the command again")
	}
	moves := plan(node, manifest)
	if err := r.prepare(ctx, node, moves); err != nil {
		for _, item := range moves {
			_ = os.RemoveAll(item.Path + newSuffix)
		}
		return err
	}
	// From here on the record decides. The new files must stay until every
	// rename is done.
	if _, err := Finish(node.ConfigFile); err != nil {
		return err
	}
	if !manifest.has(databaseName) {
		_, _ = fmt.Fprintln(r.Log, "The backup has no database, because the node used an external one. Restore that with its own tools")
	}
	r.Label(ctx)
	_, _ = fmt.Fprintln(r.Log, "Restored. Start the service to use it")
	for _, item := range moves {
		if kept, _ := exists(item.Old); kept {
			_, _ = fmt.Fprintf(r.Log, "What was there before has the ending %s. Delete it when the node works\n", oldSuffix)
			break
		}
	}
	return nil
}

// check reads the whole backup once and returns where it belongs.
func (r Restore) check() (Manifest, Node, error) {
	// The settings are read from a copy, because they say where the rest goes.
	work, err := os.MkdirTemp("", "edgelet-kube-restore-")
	if err != nil {
		return Manifest{}, Node{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	manifest, err := r.read(func(file File, body io.Reader) error {
		if !strings.HasPrefix(file.Name, "config/") {
			return nil
		}
		return writeFile(filepath.Join(work, filepath.FromSlash(file.Name)), 0o600, body)
	})
	if err != nil {
		return Manifest{}, Node{}, err
	}
	if err := notNewer(manifest.Kubernetes, r.Kubernetes); err != nil {
		return Manifest{}, Node{}, err
	}
	node, err := r.Place(filepath.Join(work, filepath.FromSlash(configName)))
	if err != nil {
		return Manifest{}, Node{}, fmt.Errorf("settings of the backup: %w", err)
	}
	if manifest.has(databaseName) != (node.Database != "") {
		return Manifest{}, Node{}, errors.New("the backup and the settings do not agree about an external database. Check the EDGELET_KUBE_ variables")
	}
	return manifest, node, nil
}

func (r Restore) read(use func(File, io.Reader) error) (Manifest, error) {
	in, err := os.Open(r.File)
	if err != nil {
		return Manifest{}, fmt.Errorf("open the backup: %w", err)
	}
	defer func() { _ = in.Close() }()
	manifest, err := readArchive(in, use)
	if err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", r.File, err)
	}
	return manifest, nil
}

// notNewer refuses data of a newer Kubernetes. An older version may not be
// able to read it.
func notNewer(backup, program string) error {
	theirs, err := version.ParseSemantic(backup)
	if err != nil {
		return fmt.Errorf("%w: version %q", errDamaged, backup)
	}
	ours, err := version.ParseSemantic(program)
	if err != nil {
		return err
	}
	if ours.LessThan(theirs) {
		return fmt.Errorf("the backup is from Kubernetes %s and this program has %s. Install that version or a newer one first", backup, program)
	}
	return nil
}

// prepare does everything that can fail before the first rename. Its last
// step writes the record.
func (r Restore) prepare(ctx context.Context, node Node, moves []move) error {
	if err := r.unpack(ctx, node); err != nil {
		return err
	}
	if err := prepareMoves(moves); err != nil {
		return err
	}
	return writeRecord(node.record(), moves)
}

// unpack writes the backup beside the files it will replace.
func (r Restore) unpack(ctx context.Context, node Node) error {
	// Other users may read the kubeconfig there, so the directory is not private.
	if err := os.MkdirAll(filepath.Dir(node.ConfigFile), 0o755); err != nil { // #nosec G301 -- no secret is readable in it
		return err
	}
	for _, item := range targets(node) {
		if err := os.RemoveAll(item.path + newSuffix); err != nil {
			return err
		}
	}
	if _, err := r.read(func(file File, body io.Reader) error {
		for _, item := range targets(node) {
			rest, inside := strings.CutPrefix(file.Name, item.name)
			if !inside || (rest != "" && rest[0] != '/') {
				continue
			}
			return writeFile(item.path+newSuffix+filepath.FromSlash(rest), file.Mode.Perm(), body)
		}
		return fmt.Errorf("no place for %s", file.Name)
	}); err != nil {
		return err
	}
	if node.Database == "" {
		return nil
	}
	return checkDatabase(ctx, node.Database+newSuffix)
}

type target struct{ name, path string }

// targets maps the names in a backup to paths. The settings are last, so that
// they name the old data directory until the new data is in place.
func targets(node Node) []target {
	all := []target{{tlsName, node.tls()}, {credName, node.cred()}}
	if node.Database != "" {
		all = append(all, target{databaseName, node.Database})
	}
	return append(all,
		target{registriesName, node.Registries},
		target{configDropIns, node.ConfigFile + ".d"},
		target{configName, node.ConfigFile},
	)
}

func plan(node Node, manifest Manifest) []move {
	var moves []move
	for _, item := range targets(node) {
		moves = append(moves, move{Path: item.path, Old: item.path + oldSuffix, Place: manifest.has(item.name)})
		if item.name != databaseName {
			continue
		}
		// A server that was killed leaves these. SQLite would add the old log
		// or journal to the new database. They keep the name that belongs to the old one.
		for _, part := range []string{"-wal", "-shm", "-journal"} {
			moves = append(moves, move{Path: item.path + part, Old: item.path + oldSuffix + part})
		}
	}
	return moves
}

// prepareMoves makes the renames possible and removes what an earlier restore
// set aside, where nothing replaces it.
func prepareMoves(moves []move) error {
	for _, item := range moves {
		there, err := exists(item.Path)
		if err != nil {
			return err
		}
		if !there {
			if err := os.RemoveAll(item.Old); err != nil {
				return err
			}
		}
		if !item.Place {
			continue
		}
		if err := syncDir(filepath.Dir(item.Path)); err != nil {
			return err
		}
		if info, err := os.Stat(item.Path + newSuffix); err != nil {
			return err
		} else if info.IsDir() {
			if err := syncDir(item.Path + newSuffix); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeRecord(path string, moves []move) error {
	body, err := json.Marshal(moves)
	if err != nil {
		return err
	}
	if err := writeFile(path+newSuffix, 0o600, strings.NewReader(string(body))); err != nil {
		return err
	}
	if err := os.Rename(path+newSuffix, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// Finish ends a restore that has a record, and reports whether there was one.
// It can stop at any point and run again. The server calls it before it opens
// the data directory, with Hold.
func Finish(configFile string) (bool, error) {
	record := configFile + recordSuffix
	body, err := os.ReadFile(record) // #nosec G304 -- the record is beside the settings file
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var moves []move
	if err := json.Unmarshal(body, &moves); err != nil {
		return false, fmt.Errorf("read %s: %w", record, err)
	}
	for _, item := range moves {
		if err := item.apply(); err != nil {
			return false, fmt.Errorf("finish the restore: %w", err)
		}
	}
	if err := os.Remove(record); err != nil {
		return false, err
	}
	return true, syncDir(filepath.Dir(record))
}

func (m move) apply() error {
	if m.Place {
		waiting, err := exists(m.Path + newSuffix)
		if err != nil {
			return err
		}
		if !waiting {
			return nil
		}
	}
	there, err := exists(m.Path)
	if err != nil {
		return err
	}
	if there {
		if err := os.RemoveAll(m.Old); err != nil {
			return err
		}
		if err := os.Rename(m.Path, m.Old); err != nil {
			return err
		}
	}
	if m.Place {
		if err := os.Rename(m.Path+newSuffix, m.Path); err != nil {
			return err
		}
	}
	if !there && !m.Place {
		return nil
	}
	return syncDir(filepath.Dir(m.Path))
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// writeFile writes a new file with its directories.
func writeFile(path string, mode os.FileMode, body io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode) // #nosec G304 -- a fixed name below the data or settings directory
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, body); err != nil {
		_ = out.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	return out.Close()
}

func isInvalid(err error) bool { return errors.Is(err, syscall.EINVAL) }
