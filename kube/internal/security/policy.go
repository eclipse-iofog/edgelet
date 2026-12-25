package security

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
)

// ModuleName is the name of the SELinux policy module.
const ModuleName = "edgelet-kube"

// Dirs are the directories the settings can move.
type Dirs struct {
	// Data is the data directory.
	Data string
	// Storage holds the volumes of the local-path storage class.
	Storage string
}

// roots are the default data directory, which always holds containerd, and the
// one of the settings.
func (d Dirs) roots() []string {
	roots := []string{bundle.DefaultDataDir}
	if dir := filepath.Clean(d.Data); dir != bundle.DefaultDataDir {
		roots = append(roots, dir)
	}
	return roots
}

// podsDir holds the volumes of pods, below the data directory.
const podsDir = "agent/kubelet/pods"

// systemDirs hold more than our files, so they never get our labels.
var systemDirs = []string{
	"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64", "/media", "/mnt", "/opt", "/proc", "/root", "/run",
	"/sbin", "/srv", "/sys", "/tmp", "/usr", "/usr/local", "/usr/local/bin", "/var", "/var/lib", "/var/log", "/var/tmp",
}

// module returns the policy module. It is a small addition to the container
// policy of the distribution, the package container-selinux. That one has the
// types and the rules. This one says which of our files get which type.
func module(program string, dirs Dirs) string {
	var out strings.Builder
	out.WriteString("; edgelet-kube on top of container-selinux\n")
	label := func(pattern, class, kind string) {
		_, _ = fmt.Fprintf(&out, "(filecon \"%s\" %s (system_u object_r %s ((s0) (s0))))\n", pattern, class, kind)
	}
	tree := func(dir, kind string) { label(quote(dir)+"(/.*)?", "any", kind) }

	label(quote(program), "file", "container_runtime_exec_t")
	tree("/etc/edgelet-kube", "container_config_t")
	tree(paths.ContainerdState, "container_var_run_t")
	// Some distributions look up /run as /var/run.
	tree("/var"+paths.ContainerdState, "container_var_run_t")
	for _, root := range dirs.roots() {
		tree(root, "container_var_lib_t")
		// The extracted programs must not have the type above. Running such a
		// file moves the server to spc_t, where pods do not start.
		tree(filepath.Join(root, "data"), dataType)
		label(quote(filepath.Join(root, "data"))+"/[^/]*/bin(/.*)?", "file", "container_runtime_exec_t")
		tree(filepath.Join(root, podsDir), "container_file_t")
	}
	snapshots := quote(paths.ContainerdRoot) + "/[^/]*/snapshots"
	label(snapshots, "dir", "container_file_t")
	label(snapshots+"/[^/]*", "dir", "container_file_t")
	// Containers write here with a level of their own, which must stay.
	_, _ = fmt.Fprintf(&out, "(filecon \"%s/[^/]*/.*\" any ())\n", snapshots)
	label(quote(paths.ContainerdRoot)+"/[^/]*/sandboxes(/.*)?", "any", "container_ro_file_t")
	tree(dirs.Storage, "container_file_t")

	out.WriteString(`(type ` + dataType + `)
(roletype object_r ` + dataType + `)
(typeattributeset file_type (` + dataType + `))
(typeattributeset non_security_file_type (` + dataType + `))
(typeattributeset non_auth_file_type (` + dataType + `))
; What the server creates while it runs. These rules also apply to other
; container engines. The names "storage" and "data" have none, because Podman
; and the policy of k3s use them. Install creates and labels ours.
(typetransition container_runtime_t ` + dataType + ` file container_runtime_exec_t)
(typetransition container_runtime_t container_var_lib_t dir "pods" container_file_t)
`)
	return out.String()
}

// quote makes a path a pattern that matches only itself.
func quote(path string) string { return regexp.QuoteMeta(filepath.Clean(path)) }

// checkPath refuses a path that can't stand in the module, and a directory
// that holds files of the host.
func checkPath(path string) error {
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\" \t\n") {
		return fmt.Errorf("SELinux labels need an absolute path without spaces or quotes: %q", path)
	}
	if slices.Contains(systemDirs, filepath.Clean(path)) {
		return fmt.Errorf("%s holds files of the host, which must not get container labels: use a directory below it", path)
	}
	return nil
}
