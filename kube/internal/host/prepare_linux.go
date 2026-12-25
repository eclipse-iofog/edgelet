package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	bridgeModule = "br_netfilter"
	ipForward    = "net/ipv4/ip_forward"
	bridgeCall   = "net/bridge/bridge-nf-call-iptables"
	// bridgeCallIPv6 lets the rules see IPv6 between two pods.
	bridgeCallIPv6 = "net/bridge/bridge-nf-call-ip6tables"
	ipv6           = "net/ipv6"
	// modprobeTimeout limits one try to load a kernel module.
	modprobeTimeout = 30 * time.Second
)

// Config is what Prepare may change.
type Config struct {
	// ProtectKernelDefaults leaves kernel modules and sysctls unchanged.
	ProtectKernelDefaults bool
	// FilterIPv6 turns on bridge filtering for IPv6 as well.
	FilterIPv6 bool
	// BundledBin is the directory with the bundled modprobe. It is used when
	// the host has none.
	BundledBin string
	// Log receives one line per change.
	Log io.Writer
}

// Prepare loads br_netfilter, turns on IP forwarding and bridge filtering,
// and shares the mounts below / with the mount namespaces of containers.
// Systemd shares them at boot. Other init systems do not. A value that is
// already right is not written.
func Prepare(ctx context.Context, cfg Config) error {
	if !cfg.ProtectKernelDefaults {
		if err := prepareKernel(ctx, "/proc/sys", cfg, modprobe); err != nil {
			return err
		}
	}
	return shareRoot(cfg.Log)
}

func prepareKernel(ctx context.Context, sys string, cfg Config, load func(context.Context, string) error) error {
	if _, err := os.Stat(filepath.Join(sys, bridgeCall)); errors.Is(err, os.ErrNotExist) {
		if err := load(ctx, cfg.BundledBin); err != nil {
			return fmt.Errorf("load the kernel module %s: %w", bridgeModule, err)
		}
		_, _ = fmt.Fprintf(cfg.Log, "edgelet-kube: loaded the kernel module %s\n", bridgeModule)
	}
	names := []string{ipForward, bridgeCall}
	if _, err := os.Stat(filepath.Join(sys, ipv6)); err == nil && cfg.FilterIPv6 {
		names = append(names, bridgeCallIPv6)
	}
	for _, name := range names {
		if err := turnOn(sys, name, cfg.Log); err != nil {
			return err
		}
	}
	return nil
}

// modprobe loads br_netfilter with the modprobe of the host, or with the
// bundled one.
func modprobe(ctx context.Context, bundled string) error {
	ctx, cancel := context.WithTimeout(ctx, modprobeTimeout)
	defer cancel()
	var failures []error
	for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), "/sbin", "/usr/sbin", bundled) {
		path := filepath.Join(dir, "modprobe")
		if info, err := os.Stat(path); err != nil || info.IsDir() || !filepath.IsAbs(path) { // #nosec G703 -- PATH of the root service
			continue
		}
		out, err := exec.CommandContext(ctx, path, bridgeModule).CombinedOutput() // #nosec G204 G702 -- modprobe from the PATH of the root service, or the bundle
		if err == nil {
			return nil
		}
		failures = append(failures, fmt.Errorf("%s: %w: %s", path, err, strings.TrimSpace(string(out))))
		if ctx.Err() != nil {
			break
		}
	}
	if len(failures) == 0 {
		return errors.New("modprobe not found")
	}
	return errors.Join(failures...)
}

func turnOn(sys, name string, log io.Writer) error {
	path := filepath.Join(sys, name)
	key := strings.ReplaceAll(name, "/", ".")
	body, err := os.ReadFile(path) // #nosec G304 -- fixed sysctl name
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	if strings.TrimSpace(string(body)) == "1" {
		return nil
	}
	if err := os.WriteFile(path, []byte("1\n"), 0o600); err != nil {
		return fmt.Errorf("set %s=1: %w", key, err)
	}
	_, _ = fmt.Fprintf(log, "edgelet-kube: set %s=1\n", key)
	return nil
}

// shareRoot makes / and the mounts below it shared unless / is shared already.
// Without it, a volume with mount propagation cannot reach a container.
func shareRoot(log io.Writer) error {
	body, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read mounts: %w", err)
	}
	if rootShared(string(body)) {
		return nil
	}
	if err := unix.Mount("", "/", "", unix.MS_SHARED|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("share the mounts below /: %w", err)
	}
	_, _ = fmt.Fprintln(log, "edgelet-kube: made / a shared mount")
	return nil
}

// rootShared reports whether the top mount at / is shared. The last line for
// a mount point is the one on top.
func rootShared(mountinfo string) bool {
	shared := false
	for line := range strings.Lines(mountinfo) {
		fields := strings.Fields(line)
		if len(fields) < 7 || fields[4] != "/" {
			continue
		}
		shared = false
		for _, field := range fields[6:] {
			if field == "-" {
				break
			}
			if strings.HasPrefix(field, "shared:") {
				shared = true
			}
		}
	}
	return shared
}
