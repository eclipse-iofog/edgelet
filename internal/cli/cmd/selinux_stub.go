//go:build !linux

package cmd

import (
	"github.com/eclipse-iofog/edgelet/internal/cli/run"
	"github.com/spf13/cobra"
)

func newSELinuxCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "selinux",
		Short:  "SELinux policy for microservices (linux only)",
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run.NewCLIError(run.CodeInvalidArgument, "edgelet selinux is only supported on linux", nil)
		},
	}
}
