//go:build linux && !cgo

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/eclipse-iofog/edgelet/internal/config"
	"github.com/eclipse-iofog/edgelet/internal/constants"
	"github.com/eclipse-iofog/edgelet/internal/utils"
	"github.com/eclipse-iofog/edgelet/pkg/containerd"
)

func stageAndRunDaemon(args []string) error {
	engine := constants.EngineEdgelet
	subcommand := ""
	if len(args) > 1 {
		subcommand = args[1]
	}
	if subcommand == "daemon" || subcommand == "runtime-bootstrap" {
		if err := config.LoadConfig(utils.ConfigYAMLPath); err != nil {
			return fmt.Errorf("load config: %w", err)
		}
		engine = strings.ToLower(strings.TrimSpace(config.GetInstance().ContainerEngine))
	}

	if engine == constants.EngineDocker || engine == constants.EnginePodman {
		if err := containerd.StopOrphanedEmbeddedContainerd(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: stop orphaned embedded containerd: %v\n", err)
		}
	}

	fatPath, err := embeddedRuntime{
		isCurrent: dataRuntimeIsCurrent,
		prepare:   dataEnsureExtracted,
		binary:    dataRuntimeBinary,
	}.path(engine)
	if err != nil {
		return err
	}

	if len(args) > 1 && subcommand == "daemon" && os.Getenv("EDGELET_DAEMON") == "container" {
		_ = utils.RemovePIDFile()
	}

	execArgs := append([]string{filepath.Base(fatPath)}, args[1:]...)
	if err := syscall.Exec(fatPath, execArgs, os.Environ()); err != nil {
		return fmt.Errorf("exec %s: %w", fatPath, err)
	}
	return nil
}

// embeddedRuntime finds the fat runtime that belongs to this thin binary.
type embeddedRuntime struct {
	isCurrent func() bool
	prepare   func() error
	binary    func() (string, error)
}

// path returns the fat runtime to start. After an upgrade or a rollback the
// runtime on disk belongs to another version, so this one is unpacked first,
// with every engine. The embedded engine prepares its files at every start.
func (r embeddedRuntime) path(engine string) (string, error) {
	if engine == constants.EngineEdgelet || !r.isCurrent() {
		if err := r.prepare(); err != nil {
			return "", fmt.Errorf("prepare embedded runtime: %w", err)
		}
	}
	path, err := r.binary()
	if err != nil {
		return "", fmt.Errorf("locate fat runtime: %w", err)
	}
	return path, nil
}
