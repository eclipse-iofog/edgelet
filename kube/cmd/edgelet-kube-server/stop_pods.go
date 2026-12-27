//go:build linux && cgo

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	containersv1 "github.com/containerd/containerd/api/services/containers/v1"
	runtimev1 "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/eclipse-iofog/edgelet-kube/internal/boot"
	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/cleanup"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/internal/containerd"
	"github.com/eclipse-iofog/edgelet-kube/internal/control"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"github.com/eclipse-iofog/edgelet-kube/scripts/airgap"
)

// maxPodGrace is the longest time a container gets to stop.
const maxPodGrace = time.Minute

// logDir holds the directory with the pod logs.
const logDir = "/var/log"

// stopPods stops all pods while the server is stopped. It starts containerd
// for that time. Without kubelet nothing starts the containers again.
// The next start of the server starts the pods again, except after remove:
// then the pods and everything they left on the host are gone. The data
// directory stays in both cases.
func stopPods(remove bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	loaded, err := config.Load(os.Args, os.LookupEnv)
	if err != nil {
		return err
	}
	// The network teardown looks up iptables in PATH, as in the server.
	if err := control.PreferBundledBin(loaded.PreferBundledBin); err != nil {
		return err
	}
	known := cleanup.ReadTasks(paths.ContainerdState)
	stored, podErr := endPods(ctx, loaded, remove)
	if errors.Is(podErr, boot.ErrRunning) || !remove {
		return podErr
	}
	if ctx.Err() != nil {
		return podErr
	}
	if podErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: some pods did not stop, removing what they left: %v\n", podErr)
	}
	if err := cleanup.Remove(ctx, cleanup.Host{
		Socket:  paths.ContainerdSocket,
		State:   paths.ContainerdState,
		Mounts:  []string{filepath.Join(loaded.DataDir, "agent", "kubelet"), paths.ContainerdRoot},
		PodCIDR: loaded.NodePodCIDR,
		LogDir:  logDir,
		Log:     os.Stdout,
	}, append(known, stored...)); err != nil {
		return fmt.Errorf("clean up: %w", err)
	}
	return nil
}

// endPods returns the containers that containerd knew before.
func endPods(ctx context.Context, loaded config.Server, remove bool) ([]cleanup.Task, error) {
	if _, err := os.Stat(paths.ContainerdRoot); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	driver, _ := cgroup.Detect()
	// Containerd writes many lines. They matter only when it does not start.
	var log lockedBuffer
	socket, end, err := boot.StartRuntime(ctx, boot.Config{
		PauseImage:   airgap.ByDigest(loaded.SystemDefaultRegistry, loaded.PauseImage),
		CgroupDriver: driver,
		Log:          &log,
	})
	if err != nil {
		if lines := log.last(5); lines != "" {
			_, _ = fmt.Fprintf(os.Stderr, "Last lines of containerd:\n%s", lines)
		}
		return nil, err
	}
	defer end()
	conn, err := containerd.Dial(socket)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	stored, listErr := cleanup.StoredTasks(ctx, containersv1.NewContainersClient(conn))
	return stored, errors.Join(listErr, cleanup.Pods{
		Runtime:  runtimev1.NewRuntimeServiceClient(conn),
		MaxGrace: maxPodGrace,
		Remove:   remove,
		LogDir:   logDir,
		Log:      os.Stdout,
	}.StopPods(ctx))
}

// lockedBuffer keeps what several writers send.
type lockedBuffer struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

// last returns the last lines.
func (b *lockedBuffer) last(count int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := slices.Collect(strings.Lines(b.text.String()))
	return strings.Join(lines[max(0, len(lines)-count):], "")
}
