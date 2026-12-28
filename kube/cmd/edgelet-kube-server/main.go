//go:build linux && cgo

// Package main is the fat runtime.
// server starts containerd, imports images while it opens the datastore, and
// starts kube-apiserver, the bridge conflist, kube-controller-manager,
// kubelet, and kube-proxy. Addon manifests are applied
// after the API server is ready. The load balancer controller starts then
// and writes the node IP onto LoadBalancer Services.
// The containerd child serves containerd and returns.
// stop-pods and cleanup work on the pods while the server is stopped.
// backup and restore save the state of the node and put it back.
// selinux installs, checks, or removes the SELinux policy module.
// kubectl, ctr, and crictl are recognized from argv0.
package main

/*
static void edgeletKubeRuntime(void) {}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/eclipse-iofog/edgelet-kube/internal/backup"
	"github.com/eclipse-iofog/edgelet-kube/internal/boot"
	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/internal/containerd"
	"github.com/eclipse-iofog/edgelet-kube/internal/control"
	"github.com/eclipse-iofog/edgelet-kube/internal/datastore"
	"github.com/eclipse-iofog/edgelet-kube/internal/dispatch"
	"github.com/eclipse-iofog/edgelet-kube/internal/host"
	"github.com/eclipse-iofog/edgelet-kube/internal/kubectl"
	"github.com/eclipse-iofog/edgelet-kube/internal/logfile"
	"github.com/eclipse-iofog/edgelet-kube/internal/memory"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"github.com/eclipse-iofog/edgelet-kube/internal/stage"
	"github.com/eclipse-iofog/edgelet-kube/scripts/airgap"
)

const readyLine = "edgelet-kube runtime"

func main() {
	// Keep cgo linked into the fat runtime.
	C.edgeletKubeRuntime()
	if handled, err := containerd.MaybeRunChild(os.Args); handled {
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	name, ok := commandName(os.Args)
	if !ok {
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", dispatch.ErrUsage)
		os.Exit(2)
	}
	if containerd.WantsClient(name, os.Args) {
		var err error
		switch name {
		case "ctr":
			err = containerd.RunCtr(os.Args[1:])
		case "crictl":
			err = containerd.RunCrictl(os.Args[1:])
		}
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if name == "kubectl" {
		if err := kubectl.Run(os.Args[1:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if name == bundle.ServerCommand {
		if err := serve(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if name == bundle.StopPodsCommand || name == bundle.CleanupCommand {
		if err := stopPods(name == bundle.CleanupCommand); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if name == bundle.SELinuxCommand {
		if err := selinux(os.Args); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if name == bundle.BackupCommand || name == bundle.RestoreCommand {
		run := backupNode
		if name == bundle.RestoreCommand {
			run = restoreNode
		}
		if err := run(os.Args); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: %v\n", err)
			os.Exit(1)
		}
		return
	}
	_, _ = fmt.Printf("%s %s\n", readyLine, name)
}

// serve starts containerd and opens the datastore while images are imported.
// The bridge conflist is written before kubelet. kubelet and kube-proxy start
// with kube-controller-manager, after image import returns.
// Addon manifests are applied once the API server is ready. The load
// balancer controller starts with them.
// Without permission to create the runtime directories, serve returns after
// the ready line and does not open the API port.
func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)
	release, err := backup.Hold(paths.ContainerdState)
	if err == nil {
		defer release()
	} else if !errors.Is(err, os.ErrPermission) {
		return err
	}
	loaded, err := loadFinished()
	if err != nil {
		return err
	}
	if err := logfile.Start(ctx, loaded.Log, loaded.AlsoLogToStderr); err != nil {
		return err
	}
	if err := protect(&loaded); err != nil {
		return err
	}
	driver, reason := cgroup.Detect()
	_, _ = fmt.Printf("edgelet-kube: cgroup driver %s: %s\n", driver, reason)
	if err := cgroup.CheckHost(driver); err != nil {
		if !errors.Is(err, cgroup.ErrNotV2) || !control.CgroupV1Allowed(loaded.KubeletArg) {
			return err
		}
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: warning: continuing because kubelet-arg sets fail-cgroupv1=false: %v\n", err)
	}
	if driver == cgroup.Cgroupfs {
		if group, err := cgroup.LeaveRoot(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: warning: staying in the root cgroup: %v\n", err)
		} else if group != "" {
			_, _ = fmt.Printf("edgelet-kube: moved to cgroup %s\n", group)
		}
	}
	if err := prepareHost(ctx, loaded); err != nil {
		return err
	}
	// The containerd child inherits PATH. The bridge plugin looks up iptables there.
	if err := control.PreferBundledBin(loaded.PreferBundledBin); err != nil {
		return err
	}
	var store *datastore.Store
	proc, err := boot.Start(ctx, boot.Config{
		RegistryFile:           loaded.PrivateRegistry,
		DisableDefaultEndpoint: loaded.DisableDefaultRegistryEndpoint,
		PauseImage:             airgap.ByDigest(loaded.SystemDefaultRegistry, loaded.PauseImage),
		Registry:               loaded.SystemDefaultRegistry,
		Images:                 stage.Images(loaded),
		CgroupDriver:           driver,
		SELinux:                loaded.SELinux,
		Fail:                   fail,
		Datastore: func(ctx context.Context) error {
			opened, err := datastore.Open(ctx, datastore.Config{
				DataDir:           loaded.DataDir,
				Endpoint:          loaded.DatastoreEndpoint,
				CAFile:            loaded.DatastoreCAFile,
				CertFile:          loaded.DatastoreCertFile,
				KeyFile:           loaded.DatastoreKeyFile,
				NATSCreds:         loaded.DatastoreNATSCreds,
				SecretsEncryption: loaded.SecretsEncryption,
			})
			if err != nil {
				return err
			}
			store = opened
			return nil
		},
	})
	if err != nil {
		if store != nil {
			store.Close()
		}
		if failure := containerdFailure(ctx); failure != nil {
			return failure
		}
		if ctx.Err() != nil || errors.Is(err, os.ErrPermission) {
			_, _ = fmt.Printf("%s %s\n", readyLine, bundle.ServerCommand)
			return nil
		}
		return err
	}
	defer proc.Stop()
	defer store.Close()
	api, err := control.Start(ctx, control.Config{Server: loaded, CgroupDriver: driver, Store: store, Runtime: proc.Wait})
	if err != nil {
		if ctx.Err() != nil {
			return containerdFailure(ctx)
		}
		return err
	}
	defer api.Stop()
	keepGC := memory.LowerAfterStart()
	defer keepGC()
	_, _ = fmt.Printf("%s %s\n", readyLine, bundle.ServerCommand)
	select {
	case <-ctx.Done():
		return containerdFailure(ctx)
	case err := <-api.Failed():
		if ctx.Err() != nil {
			return containerdFailure(ctx)
		}
		return err
	}
}

// prepareHost readies the kernel and the mounts for pods. Without root it
// changes nothing, and the server then stops at the runtime directories.
func prepareHost(ctx context.Context, loaded config.Server) error {
	if os.Geteuid() != 0 {
		return nil
	}
	// The bundled modprobe is beside this program.
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	return host.Prepare(ctx, host.Config{
		ProtectKernelDefaults: loaded.ProtectKernelDefaults,
		FilterIPv6:            !loaded.DisableNetworkPolicy,
		BundledBin:            filepath.Dir(exe),
		Log:                   os.Stdout,
	})
}

// containerdFailure is the reason ctx ended when containerd could not be kept
// running, and nil after a signal. The init system starts the server again
// after an error.
func containerdFailure(ctx context.Context) error {
	if cause := context.Cause(ctx); errors.Is(cause, boot.ErrContainerd) {
		return cause
	}
	return nil
}

func commandName(args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	base := filepath.Base(args[0])
	if bundle.Client(base) {
		return base, true
	}
	flag := "--" + bundle.DataDirFlag
	for i := 1; i < len(args); i++ {
		switch {
		case args[i] == flag:
			i++
		case strings.HasPrefix(args[i], flag+"="):
		case bundle.Runtime(args[i]):
			return args[i], true
		}
	}
	return "", false
}
