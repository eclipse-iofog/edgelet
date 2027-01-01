//go:build linux

package cri

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/containerapply"
	"github.com/eclipse-iofog/edgelet/internal/models"
	goselinux "github.com/opencontainers/selinux/go-selinux"
	"golang.org/x/sys/unix"
)

// PrepareHostTmpfs mounts sized tmpfs directories used as CRI bind sources.
// labels reports whether this host is ready for SELinux labels.
func PrepareHostTmpfs(diskDir string, ms *models.Microservice, labels bool) error {
	if ms == nil {
		return nil
	}
	for _, t := range ms.Tmpfs {
		p := strings.TrimSpace(t.ContainerPath)
		if p == "" {
			continue
		}
		host := containerapply.TmpfsHostDir(diskDir, ms.MicroserviceUUID, p)
		if err := os.MkdirAll(host, 0o755); err != nil { // #nosec G301 -- tmpfs mountpoint must be traversable
			return fmt.Errorf("create tmpfs directory %s: %w", host, err)
		}
		if err := mountTmpfs("tmpfs", host, containerapply.DockerTmpfsOptions(t), labels); err != nil {
			return err
		}
	}
	if ms.ShmSize != nil && *ms.ShmSize > 0 {
		host := containerapply.ShmHostDir(diskDir, ms.MicroserviceUUID)
		if err := os.MkdirAll(host, 0o755); err != nil { // #nosec G301 -- /dev/shm mountpoint must be traversable
			return fmt.Errorf("create shm directory %s: %w", host, err)
		}
		if err := mountTmpfs("shm", host, fmt.Sprintf("mode=1777,size=%d", *ms.ShmSize), labels); err != nil {
			return err
		}
	}
	return nil
}

// Replaced in tests, which run without root and on hosts without SELinux.
var (
	mountFS   = unix.Mount
	unmountFS = unix.Unmount
	fileLabel = goselinux.LfileLabel
	setLabel  = goselinux.LsetFileLabel
)

// mountTmpfs mounts a tmpfs at host. SELinux gives a new tmpfs a type that
// containers can't write to, so with labels it gets the label of the directory
// above it, which containers can use.
func mountTmpfs(source, host, opts string, labels bool) error {
	label := ""
	if labels {
		var err error
		if label, err = fileLabel(filepath.Dir(host)); err != nil {
			return fmt.Errorf("read the SELinux label for %s: %w", host, err)
		}
	}
	err := mountFS(source, host, "tmpfs", uintptr(unix.MS_NOSUID|unix.MS_NOEXEC|unix.MS_NODEV), opts)
	mounted := err == nil
	if err != nil && !errors.Is(err, unix.EBUSY) {
		return fmt.Errorf("mount %s at %s: %w", source, host, err)
	}
	if label == "" {
		return nil
	}
	if err := setLabel(host, label); err != nil {
		if mounted {
			_ = unmountFS(host, unix.MNT_DETACH)
		}
		return fmt.Errorf("set the SELinux label of %s: %w", host, err)
	}
	return nil
}

// ReleaseHostTmpfs unmounts per-microservice tmpfs and shm host directories.
func ReleaseHostTmpfs(diskDir, msUUID string) {
	msUUID = strings.TrimSpace(msUUID)
	if msUUID == "" {
		return
	}
	shm := containerapply.ShmHostDir(diskDir, msUUID)
	_ = unix.Unmount(shm, unix.MNT_DETACH)
	tmpfsRoot := filepath.Join(strings.TrimSpace(diskDir), "volumes", "microservices", msUUID, "tmpfs")
	entries, err := os.ReadDir(tmpfsRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = unix.Unmount(filepath.Join(tmpfsRoot, e.Name()), unix.MNT_DETACH)
	}
}
