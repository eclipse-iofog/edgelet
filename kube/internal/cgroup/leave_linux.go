package cgroup

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ServerGroup is the cgroup of the server on a host without a service manager
// that gives it one.
const ServerGroup = "edgelet-kube"

// LeaveRoot moves this process out of the root cgroup into its own one, so
// that its memory and CPU time are counted. It returns the new cgroup, or an
// empty name when the process already is in another cgroup. Processes started
// later follow.
func LeaveRoot() (string, error) {
	// With kubelet's cgroup v1 option, a server runs without cgroup v2.
	if kind, err := kindOf(Root); err != nil || kind != mountV2 {
		return "", err
	}
	return leaveRoot(Root, "/proc/self/cgroup", os.Getpid())
}

func leaveRoot(root, self string, pid int) (string, error) {
	body, err := os.ReadFile(self) // #nosec G304 -- cgroup file of this process
	if err != nil {
		return "", fmt.Errorf("read own cgroup: %w", err)
	}
	inRoot := false
	for line := range strings.Lines(string(body)) {
		if path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			inRoot = path == "/"
		}
	}
	if !inRoot {
		return "", nil
	}
	group := filepath.Join(root, ServerGroup)
	if err := os.MkdirAll(group, 0o755); err != nil { // #nosec G301 -- cgroup directories are readable
		return "", fmt.Errorf("create cgroup: %w", err)
	}
	if err := os.WriteFile(filepath.Join(group, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return "", fmt.Errorf("enter cgroup: %w", err)
	}
	return "/" + ServerGroup, nil
}
