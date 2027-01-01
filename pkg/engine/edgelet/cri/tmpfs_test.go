//go:build linux

package cri

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/eclipse-iofog/edgelet/internal/models"
)

func TestPrepareHostTmpfsLabels(t *testing.T) {
	denied := errors.New("denied")
	tests := map[string]struct {
		labels             bool
		mount, read, write error
		wantErr            error
		mounts, unmounts   int
		labeled            []string
	}{
		"labels off":       {mounts: 2},
		"labels on":        {labels: true, mounts: 2, labeled: []string{"tmpfs/run_app", "shm"}},
		"mounted before":   {labels: true, mount: unix.EBUSY, mounts: 2, labeled: []string{"tmpfs/run_app", "shm"}},
		"mount fails":      {labels: true, mount: unix.EPERM, wantErr: unix.EPERM, mounts: 1},
		"label unreadable": {labels: true, read: denied, wantErr: denied},
		"label refused":    {labels: true, write: denied, wantErr: denied, mounts: 1, unmounts: 1},
		// A mount from an earlier attempt can be in use.
		"refused on an old mount": {labels: true, mount: unix.EBUSY, write: denied, wantErr: denied, mounts: 1},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			oldMount, oldUnmount, oldRead, oldSet := mountFS, unmountFS, fileLabel, setLabel
			t.Cleanup(func() { mountFS, unmountFS, fileLabel, setLabel = oldMount, oldUnmount, oldRead, oldSet })
			disk := t.TempDir()
			root := filepath.Join(disk, "volumes", "microservices", "ms-1")
			mounts, unmounts := 0, 0
			var labeled []string
			mountFS = func(_, _, _ string, _ uintptr, _ string) error { mounts++; return test.mount }
			unmountFS = func(string, int) error { unmounts++; return nil }
			fileLabel = func(path string) (string, error) { return "label of " + path, test.read }
			setLabel = func(path, label string) error {
				if test.write != nil {
					return test.write
				}
				if want := "label of " + filepath.Dir(path); label != want {
					t.Errorf("%s got %q, want %q", path, label, want)
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					t.Fatal(err)
				}
				labeled = append(labeled, rel)
				return nil
			}

			shm := int64(1 << 20)
			ms := &models.Microservice{
				MicroserviceUUID: "ms-1",
				Tmpfs:            []models.TmpfsMount{{ContainerPath: "/run/app"}},
				ShmSize:          &shm,
			}
			if err := PrepareHostTmpfs(disk, ms, test.labels); !errors.Is(err, test.wantErr) {
				t.Fatalf("error %v, want %v", err, test.wantErr)
			}
			if mounts != test.mounts || unmounts != test.unmounts || !slices.Equal(labeled, test.labeled) {
				t.Errorf("mounts %d, unmounts %d, labeled %v; want %d, %d, %v", mounts, unmounts, labeled, test.mounts, test.unmounts, test.labeled)
			}
		})
	}
}
