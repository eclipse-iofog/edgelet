package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Node is where a node keeps its state.
type Node struct {
	// DataDir is the data directory.
	DataDir string
	// Database is the SQLite file. Empty with an external database.
	Database string
	// ConfigFile is the settings file. Its drop-ins are beside it.
	ConfigFile string
	// Registries is the registries file.
	Registries string
}

func (n Node) tls() string  { return filepath.Join(n.DataDir, "server", "tls") }
func (n Node) cred() string { return filepath.Join(n.DataDir, "server", "cred") }

// record is the list of renames of a restore that has not ended.
func (n Node) record() string { return n.ConfigFile + recordSuffix }

// Create writes a backup of the node to a new file. The server can run.
func Create(ctx context.Context, node Node, name, kubernetes, to string, log io.Writer) (err error) {
	if _, err := os.Stat(filepath.Join(node.tls(), "ca.key")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("there is no cluster in %s yet", node.DataDir)
		}
		return err
	}
	unlock, err := lock(node.DataDir)
	if err != nil {
		return err
	}
	defer unlock()
	// Until the restore is finished, the files belong to two clusters.
	if there, err := exists(node.record()); err != nil {
		return err
	} else if there {
		return errors.New("a restore was interrupted. Start the server once to finish it, then make the backup")
	}
	// The file has the keys of the cluster.
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the operator names the file
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s exists already. Name a new file", to)
		}
		return fmt.Errorf("create the backup: %w", err)
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(to)
		}
	}()
	// The snapshot is written to the data directory. The backup can be on a
	// network or USB file system that SQLite can't use.
	work := filepath.Join(node.DataDir, workName)
	if err := os.RemoveAll(work); err != nil {
		return fmt.Errorf("remove the work directory of an interrupted backup: %w", err)
	}
	if err := os.Mkdir(work, 0o700); err != nil {
		return fmt.Errorf("create a work directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	members, err := collect(ctx, node, filepath.Join(work, "state.db"))
	if err != nil {
		return err
	}
	manifest := Manifest{Format: format, Created: time.Now().UTC().Truncate(time.Second), Kubernetes: kubernetes, Node: name}
	if err := writeArchive(out, manifest, members); err != nil {
		return fmt.Errorf("write the backup: %w", err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("write the backup: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("write the backup: %w", err)
	}
	if err := syncDir(filepath.Dir(to)); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(log, "Saved node %s to %s\n", name, to)
	_, _ = fmt.Fprintln(log, "The file has the private keys of the cluster. Keep it safe")
	if node.Database == "" {
		_, _ = fmt.Fprintln(log, "The external database is not in it. Back it up with its own tools")
	}
	_, _ = fmt.Fprintln(log, "Volumes and images are not in it")
	return nil
}

func collect(ctx context.Context, node Node, work string) ([]member, error) {
	var all []member
	// The database comes last. It is the largest, and a restore reads the
	// settings first.
	for _, item := range []struct{ name, path string }{
		{configName, node.ConfigFile},
		{registriesName, node.Registries},
	} {
		found, err := small(item.name, item.path)
		if err != nil {
			return nil, err
		}
		all = append(all, found...)
	}
	for _, item := range []struct{ name, path, suffix string }{
		{configDropIns, node.ConfigFile + ".d", ".yaml"},
		{tlsName, node.tls(), ""},
		{credName, node.cred(), ""},
	} {
		entries, err := os.ReadDir(item.path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), item.suffix) {
				continue
			}
			found, err := small(item.name+"/"+entry.Name(), filepath.Join(item.path, entry.Name()))
			if err != nil {
				return nil, err
			}
			all = append(all, found...)
		}
	}
	if node.Database == "" {
		return all, nil
	}
	if err := snapshot(ctx, node.Database, work); err != nil {
		return nil, err
	}
	database, err := fromFile(databaseName, work)
	if err != nil {
		return nil, err
	}
	return append(all, database), nil
}

// small reads a file that may be missing.
func small(name, path string) ([]member, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	body, err := os.ReadFile(path) // #nosec G304 -- a settings or key file of this node
	if err != nil {
		return nil, err
	}
	return []member{fromMemory(name, info.Mode().Perm(), body)}, nil
}

func syncDir(path string) error {
	dir, err := os.Open(path) // #nosec G304 -- the directory of a file this program wrote
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	// Some file systems, such as FAT and network ones, can't sync a directory.
	if err := dir.Sync(); err != nil && !errors.Is(err, errors.ErrUnsupported) && !isInvalid(err) {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return nil
}
