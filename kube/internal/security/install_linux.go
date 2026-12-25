package security

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	goselinux "github.com/opencontainers/selinux/go-selinux"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/cleanup"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
)

const imageLabel = "system_u:object_r:container_file_t:s0"

// Setup installs and removes the policy module.
type Setup struct {
	// Program is the installed binary.
	Program string
	// Dirs are the directories of the settings.
	Dirs Dirs
	// PodsRun reports whether containers run now.
	PodsRun func() bool
	// Log receives one line per step.
	Log io.Writer
}

// Install loads the policy module and labels what is on disk. It can run
// again after an upgrade or a change of the settings.
func (s Setup) Install(ctx context.Context) error {
	if !goselinux.GetEnabled() {
		return errors.New("this host does not run SELinux")
	}
	for _, path := range []string{s.Program, s.Dirs.Data, s.Dirs.Storage} {
		if err := checkPath(path); err != nil {
			return err
		}
	}
	for _, dir := range []string{bundle.DefaultDataDir, s.Dirs.Data, s.Dirs.Storage} {
		if err := checkLinks(dir); err != nil {
			return err
		}
	}
	if goselinux.SecurityCheckContext("system_u:object_r:container_runtime_exec_t:s0") != nil {
		return errors.New("the container policy is missing: install the package container-selinux of your distribution")
	}
	unlabeled, err := unlabeledImages(paths.ContainerdRoot)
	if err != nil {
		return err
	}
	if len(unlabeled) > 0 && s.PodsRun() {
		return errors.New("the images on this node have no container label, and they can't get one while pods run: stop the server, run edgelet-kube stop-pods, and try again")
	}
	if err := s.load(ctx); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(s.Log, "edgelet-kube: loaded the SELinux policy module %s\n", ModuleName)
	for _, dir := range []string{filepath.Join(s.Dirs.Data, "data"), s.Dirs.Storage, filepath.Dir(paths.ContainerdRoot)} {
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- containerd and kubelet traverse these directories
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	if err := s.restore(ctx); err != nil {
		return err
	}
	for _, path := range unlabeled {
		if err := goselinux.LsetFileLabel(path, imageLabel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("label the image files: %w", err)
		}
	}
	_, _ = fmt.Fprintf(s.Log, "edgelet-kube: labeled the files, %d of them in images\n", len(unlabeled))
	return nil
}

// Remove unloads the module. Files that still have its type count as
// unlabeled until something labels them again.
func (s Setup) Remove(ctx context.Context) error {
	if !goselinux.GetEnabled() || !ReadSELinux().Policy {
		return nil
	}
	if err := run(ctx, "semodule", "-r", ModuleName); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(s.Log, "edgelet-kube: removed the SELinux policy module %s\n", ModuleName)
	return nil
}

func (s Setup) load(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "edgelet-kube-selinux-")
	if err != nil {
		return fmt.Errorf("write the policy module: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The module gets the name of the file.
	file := filepath.Join(dir, ModuleName+".cil")
	if err := os.WriteFile(file, []byte(module(s.Program, s.Dirs)), 0o600); err != nil {
		return fmt.Errorf("write the policy module: %w", err)
	}
	return run(ctx, "semodule", "-i", file)
}

// restore labels everything but the content of images. Without -F it leaves
// files alone that already have a container type, because volumes of running
// pods have a level of their own.
func (s Setup) restore(ctx context.Context) error {
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read mounts: %w", err)
	}
	var found []string
	for _, path := range []string{s.Program, "/etc/edgelet-kube", bundle.DefaultDataDir, s.Dirs.Data, s.Dirs.Storage, paths.ContainerdState} {
		if _, err := os.Lstat(path); err == nil {
			found = append(found, path)
		}
	}
	return run(ctx, "restorecon", restoreArgs(found, s.Dirs, string(mounts), s.PodsRun())...)
}

// restoreArgs leaves out the directories in which pods mount something.
// restorecon follows a mount, so a host directory that a pod mounts there
// would get a container label itself. What pods create has a label already.
func restoreArgs(found []string, dirs Dirs, mountinfo string, podsRun bool) []string {
	args := []string{"-R"}
	busy := func(dir string) bool { return podsRun || len(cleanup.MountsBelow(mountinfo, dir)) > 0 }
	for _, root := range dirs.roots() {
		if pods := filepath.Join(root, podsDir); busy(pods) {
			args = append(args, "-e", pods)
		}
	}
	for _, path := range found {
		if path != paths.ContainerdState || !busy(path) {
			args = append(args, path)
		}
	}
	return args
}

// checkLinks refuses a path with a symbolic link in it. SELinux looks up the
// label of a file by its real path, which our policy would not name.
func checkLinks(path string) error {
	path = filepath.Clean(path)
	existing := path
	for {
		if _, err := os.Lstat(existing); !errors.Is(err, os.ErrNotExist) {
			break
		}
		existing = filepath.Dir(existing)
	}
	target, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", path, err)
	}
	if target != existing {
		return fmt.Errorf("%s is a symbolic link to %s, and SELinux labels do not follow links: use the real path in the settings, or replace the link with a bind mount", existing, target)
	}
	return nil
}

// unlabeledImages lists the files of unpacked images that containers can't
// read. Images that containerd unpacked before the policy was there have them.
func unlabeledImages(root string) ([]string, error) {
	dirs, err := filepath.Glob(filepath.Join(root, "*", "snapshots"))
	if err != nil {
		return nil, fmt.Errorf("list the images: %w", err)
	}
	var found []string
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			label, err := goselinux.LfileLabel(path)
			if err != nil && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			switch labelType(label) {
			case "container_file_t", "container_ro_file_t":
			default:
				found = append(found, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read the labels of the images: %w", err)
		}
	}
	return found, nil
}

// run runs a program of the host.
func run(ctx context.Context, name string, args ...string) error {
	path, err := exec.LookPath(name)
	if err != nil {
		return fmt.Errorf("%s is missing: install the package policycoreutils", name)
	}
	out, err := exec.CommandContext(ctx, path, args...).CombinedOutput() // #nosec G204 -- fixed program names from the PATH of root
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}
