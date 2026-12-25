package security

import (
	"errors"
	"fmt"
	"strings"

	goselinux "github.com/opencontainers/selinux/go-selinux"
)

const (
	// daemonType is the SELinux type the daemon must run in. The policy lets it
	// start confined containers.
	daemonType = "container_runtime_t"
	// dataType is the type our policy module adds.
	dataType = "edgelet_data_t"
)

// ErrNoSELinux is returned when selinux is on for a host without SELinux.
var ErrNoSELinux = errors.New("selinux is on in config.yaml, but this host does not run SELinux")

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

// Labels reports whether microservices get SELinux labels. wanted is the
// setting. The warning is empty when there is nothing to say. A host that is
// not ready keeps its microservices, without labels.
func Labels(host SELinuxHost, wanted bool) (labels bool, warning string, err error) {
	switch {
	case !host.Enabled && wanted:
		return false, "", ErrNoSELinux
	case !host.Enabled:
		return false, "", nil
	case !wanted:
		return false, "This host runs SELinux, but selinux is off in config.yaml, so SELinux does not separate microservices", nil
	case !host.Policy:
		return false, "SELinux does not separate microservices, because the policy of Edgelet is not installed. Run: edgelet selinux install", nil
	case host.Process != daemonType:
		return false, fmt.Sprintf("SELinux does not separate microservices, because Edgelet runs as %s and not as %s. Run: edgelet selinux install, then restart the service", host.Process, daemonType), nil
	default:
		return true, "", nil
	}
}
