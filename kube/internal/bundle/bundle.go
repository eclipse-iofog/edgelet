// Package bundle names the runtime file stored in the thin binary's zstd bundle.
package bundle

const (
	// FatName is the fat runtime file name.
	FatName = "edgelet-kube"
	// FatPath is the fat runtime path inside the bundle.
	FatPath = "bin/" + FatName

	// Program is where the binary is installed.
	Program = "/usr/local/bin/edgelet-kube"

	// DefaultDataDir is the data directory when no flag or environment variable is set.
	DefaultDataDir = "/var/lib/edgelet-kube"
	// DataDirEnv is the environment variable for the data directory.
	DataDirEnv = "EDGELET_KUBE_DATA_DIR"
	// DataDirFlag is the command-line flag for the data directory.
	DataDirFlag = "data-dir"

	// ServerCommand extracts the bundle and runs the fat runtime.
	ServerCommand = "server"
	// StopPodsCommand stops all pods while the server is stopped.
	StopPodsCommand = "stop-pods"
	// CleanupCommand removes all pods and what they leave on the host.
	CleanupCommand = "cleanup"
	// SELinuxCommand installs, checks, or removes the SELinux policy module.
	SELinuxCommand = "selinux"
	// BackupCommand saves the state of the node to a file.
	BackupCommand = "backup"
	// RestoreCommand puts a backup in place while the server is stopped.
	RestoreCommand = "restore"
)

// Runtime reports whether name is a command of the fat runtime itself.
func Runtime(name string) bool {
	switch name {
	case ServerCommand, StopPodsCommand, CleanupCommand, SELinuxCommand, BackupCommand, RestoreCommand:
		return true
	default:
		return false
	}
}

// Client reports whether name is a multicall tool dispatched to the fat runtime.
func Client(name string) bool {
	switch name {
	case "kubectl", "ctr", "crictl":
		return true
	default:
		return false
	}
}
