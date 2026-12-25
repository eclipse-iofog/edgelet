//go:build linux && cgo

package boot

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/containerd"
	"github.com/eclipse-iofog/edgelet-kube/internal/images"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
)

// Config is the containerd child and the images directory.
// Empty paths use the installed runtime directories.
type Config struct {
	// Socket is the containerd gRPC socket.
	Socket string
	// Root is the containerd persistent directory.
	Root string
	// State is the containerd transient directory.
	State string
	// CNIConfDir is the CNI configuration directory.
	CNIConfDir string
	// ImagesDir is the directory of image archives.
	ImagesDir string
	// Pull replaces the registry fetch used when ImagesDir is empty.
	Pull func(ctx context.Context, ref string) error
	// RegistryFile is the registries file. A missing file uses upstream endpoints.
	RegistryFile string
	// DisableDefaultEndpoint omits the upstream registry for names listed in RegistryFile.
	DisableDefaultEndpoint bool
	// PauseImage is the sandbox image.
	PauseImage string
	// CgroupDriver is the detected driver. Containerd does not start without it.
	CgroupDriver cgroup.Driver
	// SELinux turns on container labels.
	SELinux bool
	// Registry prefixes pin-list images. Empty leaves those names unchanged.
	Registry string
	// Settle is how long a new archive must stay unchanged before import.
	Settle time.Duration
	// Log receives containerd output. A nil Log uses standard output and error.
	Log io.Writer
	// Images are the references an empty ImagesDir pulls. Nil uses the pinned list.
	Images []string
	// Datastore opens the database while images are imported. Nil leaves it unopened.
	// Kube-apiserver is not started.
	Datastore func(ctx context.Context) error
	// Fail receives an ErrContainerd error when containerd exits again and
	// again or does not come back. Containerd is not started again after it.
	Fail func(error)
}

// Process is the containerd child started before image import. When it exits
// or stops answering, it is started again. Pods keep running.
type Process struct {
	supervisor *supervisor
	stop       context.CancelFunc
	stopped    chan struct{}

	imported  chan struct{}
	importErr error
}

// Wait returns once containerd is ready and the archives in the images
// directory are imported and pinned. Kubelet starts after it. Downloads of
// missing images can still be running.
func (p *Process) Wait(ctx context.Context) error {
	select {
	case <-p.imported:
		return p.importErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Pid is the process id of the containerd child that runs now.
func (p *Process) Pid() int {
	if p == nil {
		return 0
	}
	return p.supervisor.current().Pid()
}

// Stop ends the containerd child. It is not started again.
func (p *Process) Stop() {
	if p == nil {
		return
	}
	p.stop()
	<-p.stopped
}

// Start starts the containerd child, keeps it running until ctx is canceled,
// and opens the datastore when
// Config.Datastore is set. Images are imported and pinned at the same time,
// and Process.Wait returns when that is done. The images directory stays
// watched until ctx is canceled. Kubelet is not started.
func Start(ctx context.Context, cfg Config) (*Process, error) {
	socket, root, state, cniConf, imagesDir := cfg.paths()
	for _, dir := range []string{root, state, cniConf, filepath.Dir(socket), imagesDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- containerd and CNI traverse these directories
			return nil, fmt.Errorf("create runtime directory %s: %w", dir, err)
		}
	}
	stdout, stderr := io.Writer(os.Stdout), io.Writer(os.Stderr)
	if cfg.Log != nil {
		stdout, stderr = cfg.Log, cfg.Log
	}
	start := func(ctx context.Context) (child, error) {
		containerd.PrepareShims(ctx, state, stderr)
		return containerd.StartChild(childArgs(cfg), stdout, stderr)
	}
	first, err := start(ctx)
	if err != nil {
		return nil, err
	}
	fail := cfg.Fail
	if fail == nil {
		fail = func(error) {}
	}
	run, stop := context.WithCancel(ctx)
	proc := &Process{
		supervisor: &supervisor{
			child: first,
			start: start,
			probe: func(ctx context.Context) error {
				_, err := containerd.RuntimeVersion(ctx, socket)
				return err
			},
			fail:          fail,
			log:           stderr,
			restartDelay:  restartDelay,
			exitWindow:    exitWindow,
			readyTimeout:  readyTimeout,
			probeInterval: probeInterval,
			hangTimeout:   hangTimeout,
		},
		stop:     stop,
		stopped:  make(chan struct{}),
		imported: make(chan struct{}),
	}
	go func() {
		defer close(proc.stopped)
		proc.supervisor.run(run)
	}()
	go func() {
		defer close(proc.imported)
		if proc.importErr = waitReady(ctx, socket); proc.importErr != nil {
			return
		}
		proc.importErr = images.Run(ctx, images.Config{
			Dir:      imagesDir,
			Socket:   socket,
			Images:   cfg.Images,
			Pull:     cfg.Pull,
			Registry: cfg.Registry,
			Settle:   cfg.Settle,
			Log:      cfg.Log,
		})
	}()
	if cfg.Datastore != nil {
		if err := cfg.Datastore(ctx); err != nil {
			proc.Stop()
			return nil, err
		}
	}
	return proc, nil
}

func (cfg Config) paths() (socket, root, state, cniConf, imagesDir string) {
	socket = cfg.Socket
	if socket == "" {
		socket = paths.ContainerdSocket
	}
	root = cfg.Root
	if root == "" {
		root = paths.ContainerdRoot
	}
	state = cfg.State
	if state == "" {
		state = paths.ContainerdState
	}
	cniConf = cfg.CNIConfDir
	if cniConf == "" {
		cniConf = paths.CNIConfDir
	}
	imagesDir = cfg.ImagesDir
	if imagesDir == "" {
		imagesDir = paths.ImagesDir
	}
	return socket, root, state, cniConf, imagesDir
}

func childArgs(cfg Config) []string {
	var args []string
	add := func(name, value string) {
		if value != "" {
			args = append(args, "--"+name, value)
		}
	}
	add("address", cfg.Socket)
	add("root", cfg.Root)
	add("state", cfg.State)
	add("cni-conf-dir", cfg.CNIConfDir)
	add("private-registry", cfg.RegistryFile)
	add("pause-image", cfg.PauseImage)
	add("cgroup-driver", string(cfg.CgroupDriver))
	if cfg.SELinux {
		args = append(args, "--selinux=true")
	}
	if cfg.DisableDefaultEndpoint {
		args = append(args, "--disable-default-registry-endpoint=true")
	}
	return args
}

func waitReady(ctx context.Context, socket string) error {
	deadline := time.NewTimer(readyTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		if _, last = containerd.RuntimeVersion(ctx, socket); last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("containerd did not become ready: %w", last)
		case <-ticker.C:
		}
	}
}
