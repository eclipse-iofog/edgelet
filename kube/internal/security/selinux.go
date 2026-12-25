package security

import (
	"errors"
	"fmt"
	"strings"

	goselinux "github.com/opencontainers/selinux/go-selinux"
)

const (
	// serverType is the SELinux type the server must run in. The policy lets
	// it start confined containers, and lets systemd use its device filters.
	serverType = "container_runtime_t"
	// dataType is the type our policy module adds.
	dataType = "edgelet_kube_data_t"

	installHint = "run: edgelet-kube selinux install"
)

// ErrNoSELinux is returned when selinux is enabled on a host without SELinux.
var ErrNoSELinux = errors.New("selinux is enabled on a host without SELinux")

// SELinuxHost is the state of SELinux on this host.
type SELinuxHost struct {
	// Enabled is false on a host without SELinux.
	Enabled bool
	// Enforcing is false when SELinux only logs.
	Enforcing bool
	// Policy reports whether our policy module is loaded.
	Policy bool
	// Process is the type this process runs in.
	Process string
}

// ReadSELinux reads the state of the host.
func ReadSELinux() SELinuxHost {
	if !goselinux.GetEnabled() {
		return SELinuxHost{}
	}
	host := SELinuxHost{
		Enabled:   true,
		Enforcing: goselinux.EnforceMode() == goselinux.Enforcing,
		Policy:    goselinux.SecurityCheckContext("system_u:object_r:"+dataType+":s0") == nil,
	}
	if label, err := goselinux.CurrentLabel(); err == nil {
		host.Process = labelType(label)
	}
	return host
}

// labelType is the third part of user:role:type:level.
func labelType(label string) string {
	parts := strings.SplitN(label, ":", 4)
	if len(parts) < 3 {
		return ""
	}
	return parts[2]
}

// Labels reports whether containers get SELinux labels. Without a setting
// they do when the host can. set is false when the configuration has no
// selinux key. The warning is empty when there is nothing to say.
//
// On an enforcing host the server does not start without the policy: with the
// systemd cgroup driver no pod would start, and the reason is in no log.
func Labels(host SELinuxHost, set, value bool) (labels bool, warning string, err error) {
	if !host.Enabled {
		if set && value {
			return false, "", ErrNoSELinux
		}
		return false, "", nil
	}
	if set && !value {
		if host.Enforcing {
			return false, "selinux is false on a host that enforces SELinux: SELinux does not separate containers, and pods may not start", nil
		}
		return false, "", nil
	}
	problem := host.problem()
	switch {
	case problem == "":
		return true, "", nil
	case host.Enforcing || set:
		return false, "", fmt.Errorf("SELinux: %s, %s", problem, installHint)
	default:
		return false, fmt.Sprintf("SELinux is permissive and %s, so containers get no label. Before SELinux enforces, %s", problem, installHint), nil
	}
}

// problem is what keeps the server from giving labels.
func (h SELinuxHost) problem() string {
	if !h.Policy {
		return "the policy of edgelet-kube is not installed"
	}
	if h.Process != serverType {
		return fmt.Sprintf("the server runs as %s and not as %s", h.Process, serverType)
	}
	return ""
}
