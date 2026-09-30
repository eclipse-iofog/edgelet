//go:build linux && !cgo

package data

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/pkg/datadir"
)

// prependRuntimePath puts bundled CNI plugins and userland net aux ahead of PATH so
// CNI bridge/portmap and modprobe work on minimal hosts without distro iptables/ip.
// /usr/local/bin precedes bundle bin/ so the thin CLI wins over the fat edgelet ELF name.
func prependRuntimePath(bundleDir string) error {
	root, err := datadir.BundleRoot("")
	if err != nil {
		return err
	}
	cniPath := filepath.Join(root, "cni")
	binDir := filepath.Join(stableBundlePath(root, bundleDir), "bin")
	auxDir := filepath.Join(binDir, "aux")

	seen := make(map[string]struct{})
	var parts []string
	for _, p := range []string{
		cniPath,
		auxDir,
		"/usr/local/bin",
		binDir,
		constants.EdgeletContainerdBinDir,
		"/bin",
	} {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		parts = append(parts, p)
	}

	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		parts = append(parts, p)
	}

	os.Setenv("PATH", strings.Join(parts, ":"))
	return nil
}

func bundleModprobePath(bundleDir string) string {
	p := filepath.Join(bundleDir, "bin", "modprobe")
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

// stableBundlePath names bundleDir through data/current when that symlink points
// at it. The PATH set here is inherited by edgelet-containerd, which outlives
// Edgelet restarts and upgrades (KillMode=process); with the hash directory in
// its PATH, the second upgrade prunes that directory and the CNI bridge plugin
// can no longer find iptables, so no new pod gets a network (measured on every lab node after v1.0.3-13 -> -14 -> v1.1.0-rc.8). The
// symlink follows every upgrade, so the path stays valid.
func stableBundlePath(root, bundleDir string) string {
	current := filepath.Join(root, "current")
	resolved, err := filepath.EvalSymlinks(current)
	if err != nil {
		return bundleDir
	}
	want, err := filepath.EvalSymlinks(bundleDir)
	if err != nil || resolved != want {
		return bundleDir
	}
	return current
}
