//go:build linux

package cmd

import (
	"fmt"
	"io"

	"github.com/eclipse-iofog/edgelet/internal/cli/run"
	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/security"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/spf13/cobra"
)

const installedProgram = "/usr/local/bin/edgelet"

func newSELinuxCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "selinux",
		Short: "SELinux policy for microservices of the embedded engine",
		Long: `Manages the SELinux policy that separates microservices from the host and
from each other. It needs the package container-selinux of the distribution.

Order on a node that already runs microservices: edgelet shutdown --drain, stop the
service, edgelet selinux install, set selinux: "on" in config.yaml, start the service.
Bind mounts from the host need a container label that you set yourself.`,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Load the policy module and label the files of Edgelet",
		Long: `Loads the policy module and labels the files of Edgelet. Run it again after a
change of diskDirectory. Images from before the policy get their label once, which
needs all microservices stopped and can take some minutes.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return selinuxSetup(cmd.OutOrStdout(), func(setup security.Setup) error { return setup.Install(cmd.Context()) })
		},
	}, &cobra.Command{
		Use:   "status",
		Short: "Show the state of SELinux and of the policy module",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			printSELinux(cmd.OutOrStdout(), security.ReadSELinux())
			return nil
		},
	}, &cobra.Command{
		Use:   "remove",
		Short: "Unload the policy module",
		Long:  `Unloads the policy module. The package container-selinux stays.`,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return selinuxSetup(cmd.OutOrStdout(), func(setup security.Setup) error { return setup.Remove(cmd.Context()) })
		},
	})
	return cmd
}

func selinuxSetup(log io.Writer, do func(security.Setup) error) error {
	if err := config.LoadConfig(utils.ConfigYAMLPath); err != nil {
		return run.NewCLIError(run.CodeInternal, fmt.Sprintf("load configuration: %v", err), err)
	}
	setup := security.Setup{Program: installedProgram, DiskDir: config.GetInstance().DiskDirectory, Log: log}
	if err := do(setup); err != nil {
		return run.NewCLIError(run.CodeInternal, err.Error(), err)
	}
	return nil
}

func printSELinux(out io.Writer, host security.SELinuxHost) {
	mode := "not on this host"
	if host.Enabled {
		mode = "permissive"
	}
	if host.Enforcing {
		mode = "enforcing"
	}
	_, _ = fmt.Fprintf(out, "SELinux: %s\n", mode)
	if host.Enabled {
		_, _ = fmt.Fprintf(out, "Policy of Edgelet installed: %t\n", host.Policy)
	}
}
