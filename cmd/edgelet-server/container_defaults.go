//go:build linux && cgo

package main

import (
	"fmt"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/security"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/containerd"
)

// setContainerDefaults decides what confines microservices, and logs what is
// missing on this host.
func setContainerDefaults(cfg *config.Config) error {
	warn := func(text string) { logging.LogWarn("MAIN_DAEMON", text) }
	labels, warning, err := security.Labels(security.ReadSELinux(), cfg.SELinux)
	if err != nil {
		return err
	}
	if warning != "" {
		warn(warning)
	}
	seccomp := cfg.SeccompDefault
	if seccomp && !security.Seccomp("/") {
		warn("This kernel has no seccomp, so microservices can make every system call")
		seccomp = false
	}
	profile := false
	switch security.AppArmor("/") {
	case security.AppArmorOn:
		profile = true
	case security.AppArmorNoParser:
		warn("AppArmor is on, but /sbin/apparmor_parser is missing, so microservices run without a profile. Install the package apparmor")
	case security.AppArmorOff:
	}
	containerd.SetContainerDefaults(containerd.ContainerDefaults{Seccomp: seccomp, SELinux: labels})
	logging.LogInfo("MAIN_DAEMON", fmt.Sprintf("Microservice defaults: seccomp %s, AppArmor %s, SELinux %s", onOff(seccomp), onOff(profile), onOff(labels)))
	return nil
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}
