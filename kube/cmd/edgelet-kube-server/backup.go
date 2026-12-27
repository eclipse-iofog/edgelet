//go:build linux && cgo

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/eclipse-iofog/edgelet-kube/internal/backup"
	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/internal/control"
	"github.com/eclipse-iofog/edgelet-kube/internal/datastore"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"github.com/eclipse-iofog/edgelet-kube/internal/security"
	"github.com/eclipse-iofog/edgelet-kube/internal/version"
)

// backupNode runs edgelet-kube backup FILE. The server can run meanwhile.
func backupNode(args []string) error {
	file, err := fileArgument(args, bundle.BackupCommand)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	loaded, err := config.Load(args, os.LookupEnv)
	if err != nil {
		return err
	}
	path, err := config.Path(args, os.LookupEnv)
	if err != nil {
		return err
	}
	name, err := control.NodeName(loaded)
	if err != nil {
		return err
	}
	return backup.Create(ctx, stateOf(loaded, path), name, version.GitVersion(), file, os.Stdout)
}

// restoreNode runs edgelet-kube restore FILE. The server must be stopped.
func restoreNode(args []string) error {
	file, err := fileArgument(args, bundle.RestoreCommand)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	path, err := config.Path(args, os.LookupEnv)
	if err != nil {
		return err
	}
	return backup.Restore{
		File:       file,
		Kubernetes: version.GitVersion(),
		Place: func(configFile string) (backup.Node, error) {
			loaded, err := config.Load(append(args[:len(args):len(args)], "--config="+configFile), os.LookupEnv)
			if err != nil {
				return backup.Node{}, err
			}
			return stateOf(loaded, path), nil
		},
		RunDir:   paths.ContainerdState,
		StopPods: func(context.Context) error { return stopPods(false) },
		Label:    func(ctx context.Context) { labelRestored(ctx, args) },
		Log:      os.Stdout,
	}.Run(ctx)
}

// labelRestored gives the restored files their SELinux labels. The restore can
// create the data directory, and the restored settings can name another one than
// the policy module. Without the labels the server does not start, and names
// the command to run. So a failure is a warning here.
func labelRestored(ctx context.Context, args []string) {
	if !security.ReadSELinux().Policy {
		return
	}
	loaded, err := config.Load(args, os.LookupEnv)
	if err == nil {
		err = selinuxSetup(loaded).Install(ctx)
	}
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: warning: the restored files have no SELinux labels: %v. Before the start, run: edgelet-kube selinux install\n", err)
	}
}

func stateOf(loaded config.Server, configFile string) backup.Node {
	return backup.Node{
		DataDir:    loaded.DataDir,
		Database:   datastore.SQLiteFile(loaded.DataDir, loaded.DatastoreEndpoint),
		ConfigFile: configFile,
		Registries: loaded.PrivateRegistry,
	}
}

func fileArgument(args []string, command string) (string, error) {
	file := after(args, command)
	if file == "" || file[0] == '-' {
		return "", fmt.Errorf("usage: edgelet-kube %s FILE", command)
	}
	if os.Geteuid() != 0 {
		return "", errors.New("run this command as root")
	}
	return file, nil
}

// loadFinished reads the settings of the server. It first ends a restore that
// a power cut interrupted, which can replace the settings. Then it removes what
// an interrupted backup or restore left.
func loadFinished() (config.Server, error) {
	loaded, err := config.Load(os.Args, os.LookupEnv)
	if err != nil {
		return config.Server{}, err
	}
	path, err := config.Path(os.Args, os.LookupEnv)
	if err != nil {
		return config.Server{}, err
	}
	finished, err := backup.Finish(path)
	if err != nil {
		return config.Server{}, err
	}
	if finished {
		_, _ = fmt.Println("edgelet-kube: finished a restore that was interrupted")
		if loaded, err = config.Load(os.Args, os.LookupEnv); err != nil {
			return config.Server{}, err
		}
	}
	return loaded, backup.Clean(stateOf(loaded, path))
}
