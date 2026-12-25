package security

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
)

func TestRestoreLeavesMountsOfPodsAlone(t *testing.T) {
	const (
		dataMount = "30 1 8:1 / /var/lib/edgelet-kube rw - ext4 /dev/sdb1 rw\n"
		subPath   = "31 30 8:2 /etc /srv/kube/agent/kubelet/pods/1/volume-subpaths/host/app/0 rw - ext4 /dev/sda1 rw\n"
		rootfs    = "32 1 0:50 / /run/edgelet-kube/io.containerd.runtime.v2.task/k8s.io/1/rootfs rw - overlay overlay rw\n"
	)
	dirs := Dirs{Data: "/srv/kube", Storage: "/data"}
	found := []string{bundle.DefaultDataDir, "/srv/kube", "/data", paths.ContainerdState}
	defaultPods := filepath.Join(bundle.DefaultDataDir, podsDir)
	movedPods := filepath.Join("/srv/kube", podsDir)
	for name, test := range map[string]struct {
		mounts  string
		podsRun bool
		want    []string
	}{
		"no pods": {mounts: dataMount, want: append([]string{"-R"}, found...)},
		"mounts left by pods": {
			mounts: dataMount + subPath + rootfs,
			want:   []string{"-R", "-e", movedPods, bundle.DefaultDataDir, "/srv/kube", "/data"},
		},
		"pods run": {
			podsRun: true,
			want:    []string{"-R", "-e", defaultPods, "-e", movedPods, bundle.DefaultDataDir, "/srv/kube", "/data"},
		},
	} {
		if got := restoreArgs(found, dirs, test.mounts, test.podsRun); !slices.Equal(got, test.want) {
			t.Errorf("%s:\ngot  %q\nwant %q", name, got, test.want)
		}
	}
}

func TestCheckLinks(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "real"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	for path, ok := range map[string]bool{"real": true, "real/new/dir": true, "new": true, "link": false, "link/new": false} {
		if err := checkLinks(filepath.Join(base, path)); (err == nil) != ok {
			t.Errorf("%s: %v", path, err)
		}
	}
}
