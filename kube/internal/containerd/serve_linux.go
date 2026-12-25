//go:build linux && cgo

package containerd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/containerd/containerd/v2/cmd/containerd/command"
)

func serveChild(args []string) error {
	settings, err := ParseChildArgs(args)
	if err != nil {
		return err
	}
	if settings.StopWithParent {
		stopWithParent()
	}
	for _, dir := range []string{settings.Root, settings.State, settings.CNIConfDir, filepath.Dir(settings.Socket)} {
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- containerd and CNI traverse these directories
			return fmt.Errorf("create containerd directory: %w", err)
		}
	}
	if err := WriteConfig(settings); err != nil {
		return err
	}
	if err := useShimLogDir(filepath.Join(settings.Root, "shim-log")); err != nil {
		return err
	}
	app := command.App()
	argv := []string{
		"containerd",
		"--config", settings.ConfigFile,
		"--address", settings.Socket,
		"--root", settings.Root,
		"--state", settings.State,
		"--log-level", settings.LogLevel,
	}
	if err := app.Run(argv); err != nil {
		return fmt.Errorf("containerd: %w", err)
	}
	return nil
}

// shimLogFile is the relative path WebAssembly shims log to. They do not
// create it, and "-info" ends with an error when it is missing.
const shimLogFile = "log"

// useShimLogDir makes dir, with an empty shim log in it, the working
// directory. Containerd runs "-info" there.
func useShimLogDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create shim log directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, shimLogFile), nil, 0o600); err != nil {
		return fmt.Errorf("create shim log: %w", err)
	}
	if err := os.Chdir(dir); err != nil {
		return fmt.Errorf("open shim log directory: %w", err)
	}
	return nil
}
