package security

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/constants"
)

// ModuleName is the name of the SELinux policy module.
const ModuleName = "edgelet"

// systemDirs hold more than our files, so they never get our labels.
var systemDirs = []string{
	"/", "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64", "/media", "/mnt", "/opt", "/proc", "/root", "/run",
	"/sbin", "/srv", "/sys", "/tmp", "/usr", "/usr/local", "/usr/local/bin", "/var", "/var/lib", "/var/log", "/var/tmp",
}

const configDir = "/etc/edgelet"

// sharedDirs are the directories below diskDirectory that microservices mount.
var sharedDirs = []string{"volumes", "models", "knowledge"}

// runDirs are the directories below the run directory with the files that
// every microservice gets as /etc/hosts and /etc/resolv.conf.
var runDirs = []string{"hosts", "resolv"}

// module returns the policy module. It is a small addition to the container
// policy of the distribution, the package container-selinux. That one has the
// types and the rules. This one says which of our files get which type.
func module(program, diskDir string) string {
	var out strings.Builder
	out.WriteString("; Edgelet on top of container-selinux\n")
	label := func(pattern, class, kind string) {
		_, _ = fmt.Fprintf(&out, "(filecon \"%s\" %s (system_u object_r %s ((s0) (s0))))\n", pattern, class, kind)
	}
	tree := func(dir, kind string) { label(quote(dir)+"(/.*)?", "any", kind) }

	label(quote(program), "file", "container_runtime_exec_t")
	tree(configDir, "container_config_t")
	// Some distributions look up /run as /var/run.
	for _, dir := range []string{constants.EdgeletRunDir, "/var" + constants.EdgeletRunDir} {
		tree(dir, "container_var_run_t")
		for _, name := range runDirs {
			tree(filepath.Join(dir, name), "container_file_t")
		}
	}
	roots := []string{constants.EdgeletDataDir}
	if dir := filepath.Clean(diskDir); !slices.Contains(roots, dir) {
		roots = append(roots, dir)
	}
	for _, root := range roots {
		tree(root, "container_var_lib_t")
		// The extracted programs must not have the type above. Running such a
		// file moves the daemon to spc_t, where microservices are not confined.
		tree(filepath.Join(root, "data"), dataType)
		label(quote(filepath.Join(root, "data"))+"/[^/]*/bin(/.*)?", "file", "container_runtime_exec_t")
		for _, name := range sharedDirs {
			tree(filepath.Join(root, name), "container_file_t")
		}
	}
	tree(constants.EdgeletContainerdLibDir, "container_var_lib_t")
	label(quote(constants.EdgeletContainerdBinDir)+"(/.*)?", "file", "container_runtime_exec_t")
	label(quote(constants.EdgeletCNIPluginsDir)+"(/.*)?", "file", "container_runtime_exec_t")
	snapshots := quote(constants.EdgeletContainerdRootDir) + "/[^/]*/snapshots"
	label(snapshots, "dir", "container_file_t")
	label(snapshots+"/[^/]*", "dir", "container_file_t")
	// Containers write here with a level of their own, which must stay.
	_, _ = fmt.Fprintf(&out, "(filecon \"%s/[^/]*/.*\" any ())\n", snapshots)
	label(quote(constants.EdgeletContainerdRootDir)+"/[^/]*/sandboxes(/.*)?", "any", "container_ro_file_t")

	out.WriteString(`(type ` + dataType + `)
(roletype object_r ` + dataType + `)
(typeattributeset file_type (` + dataType + `))
(typeattributeset non_security_file_type (` + dataType + `))
(typeattributeset non_auth_file_type (` + dataType + `))
; What the daemon creates while it runs. These rules also apply to other
; container engines. The directories below diskDirectory have none, because
; their names are common. Install creates and labels them.
(typetransition container_runtime_t ` + dataType + ` file container_runtime_exec_t)
`)
	for _, name := range runDirs {
		_, _ = fmt.Fprintf(&out, "(typetransition container_runtime_t container_var_run_t dir %q container_file_t)\n", name)
	}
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
