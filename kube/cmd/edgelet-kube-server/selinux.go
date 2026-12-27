//go:build linux && cgo

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/cleanup"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"github.com/eclipse-iofog/edgelet-kube/internal/security"
)

var errSELinuxUsage = errors.New("usage: edgelet-kube selinux install|status|remove")

// selinux runs edgelet-kube selinux install, status, or remove.
func selinux(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	loaded, err := config.Load(args, os.LookupEnv)
	if err != nil {
		return err
	}
	setup := selinuxSetup(loaded)
	switch after(args, bundle.SELinuxCommand) {
	case "install":
		return setup.Install(ctx)
	case "remove":
		return setup.Remove(ctx)
	case "status":
		return printSELinux(security.ReadSELinux())
	default:
		return errSELinuxUsage
	}
}

func selinuxSetup(loaded config.Server) security.Setup {
	return security.Setup{
		Program: bundle.Program,
		Dirs:    security.Dirs{Data: loaded.DataDir, Storage: loaded.DefaultLocalStoragePath},
		PodsRun: func() bool { return len(cleanup.ReadTasks(paths.ContainerdState)) > 0 },
		Log:     os.Stdout,
	}
}

// printSELinux returns an error when pods can't start or are not confined.
func printSELinux(host security.SELinuxHost) error {
	mode := "not on this host"
	if host.Enabled {
		mode = "permissive"
	}
	if host.Enforcing {
		mode = "enforcing"
	}
	_, _ = fmt.Printf("SELinux: %s\n", mode)
	if !host.Enabled {
		return nil
	}
	_, _ = fmt.Printf("Policy of edgelet-kube installed: %t\n", host.Policy)
	if !host.Policy {
		return errors.New("run: edgelet-kube selinux install")
	}
	return nil
}

// after returns the argument that follows name.
func after(args []string, name string) string {
	for i, arg := range args {
		if arg == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// protect decides what confines the containers, and says what is missing.
func protect(loaded *config.Server) error {
	warn := func(text string) { _, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: warning: %s\n", text) }
	labels, warning, err := security.Labels(security.ReadSELinux(), loaded.Has("selinux"), loaded.SELinux)
	if err != nil {
		return err
	}
	if warning != "" {
		warn(warning)
	}
	loaded.SELinux = labels
	if loaded.SeccompDefault && !security.Seccomp("/") {
		warn("this kernel has no seccomp, so containers can make every system call")
		loaded.SeccompDefault = false
	}
	profile := "off"
	switch security.AppArmor("/") {
	case security.AppArmorOn:
		profile = "on"
	case security.AppArmorNoParser:
		warn("AppArmor is on, but /sbin/apparmor_parser is missing, so containers run without a profile. Install the package apparmor")
	case security.AppArmorOff:
	}
	_, _ = fmt.Printf("edgelet-kube: container defaults: seccomp %s, AppArmor %s, SELinux %s\n", onOff(loaded.SeccompDefault), profile, onOff(loaded.SELinux))
	return nil
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}
