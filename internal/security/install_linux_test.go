package security

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/constants"
)

func TestMountsBelow(t *testing.T) {
	mountinfo := "1 0 0:1 / / rw - ext4 a rw\n2 1 0:2 / /state rw - ext4 b rw\n3 2 0:3 / /state/x/rootfs rw - overlay c rw\n4 1 0:4 / /state2/x rw - tmpfs d rw\n"
	if got := mountsBelow(mountinfo, "/state"); !slices.Equal(got, []string{"/state/x/rootfs"}) {
		t.Fatalf("got %q", got)
	}
}

func TestMicroservicesRun(t *testing.T) {
	proc := t.TempDir()
	put(t, proc, "1/cmdline", "edgelet\x00daemon\x00")
	put(t, proc, "2/cmdline", "/x/containerd-shim-runc-v2\x00-address\x00/run/containerd/containerd.sock\x00")
	if microservicesRun(proc) {
		t.Fatal("the shim of another containerd counts as ours")
	}
	put(t, proc, "3/cmdline", "/x/containerd-shim-edgelet-v1\x00-address\x00"+constants.EdgeletContainerdSocket+"\x00")
	if !microservicesRun(proc) {
		t.Fatal("our shim was not found")
	}
}

func TestCheckLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "real/file", "")
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := checkLinks(filepath.Join(root, "real/new/dir")); err != nil {
		t.Error(err)
	}
	if checkLinks(filepath.Join(root, "link/new")) == nil {
		t.Error("a symbolic link was accepted")
	}
}
