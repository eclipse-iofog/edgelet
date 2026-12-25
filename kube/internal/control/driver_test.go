package control

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
)

func TestKubeletCgroupDriver(t *testing.T) {
	srv := config.Defaults()
	srv.NodeName = "node-a"
	srv.NodeIP = "192.0.2.10"
	srv.DataDir = t.TempDir()
	certs := certPaths{KubeletKubeconfig: filepath.Join(srv.DataDir, "kubelet.kubeconfig")}
	build := func(driver cgroup.Driver, extra ...string) ([]string, error) {
		srv.KubeletArg = extra
		return kubeletArgs(srv, driver, srv.NodeIP, certs, filepath.Join(srv.DataDir, "net.d"), filepath.Join(srv.DataDir, "bin"))
	}
	for driver, other := range map[cgroup.Driver]cgroup.Driver{cgroup.Systemd: cgroup.Cgroupfs, cgroup.Cgroupfs: cgroup.Systemd} {
		for _, extra := range [][]string{nil, {"cgroup-driver=" + string(driver)}} {
			args, err := build(driver, extra...)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(args, "--cgroup-driver="+string(driver)) {
				t.Fatalf("%s: args %v", driver, args)
			}
			loaded, err := loadKubelet(args)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.CgroupDriver != string(driver) {
				t.Fatalf("driver %s, want %s", loaded.CgroupDriver, driver)
			}
		}
		_, err := build(driver, "cgroup-driver="+string(other))
		if err == nil || !strings.Contains(err.Error(), "detected cgroup driver is "+string(driver)) {
			t.Fatalf("%s with %s: %v", driver, other, err)
		}
	}
	if _, err := build(""); err == nil {
		t.Fatal("accepted no driver")
	}
}

func TestCgroupV1Allowed(t *testing.T) {
	for _, test := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"v=2"}, false},
		{[]string{"fail-cgroupv1"}, false},
		{[]string{"fail-cgroupv1=true"}, false},
		{[]string{"fail-cgroupv1=nonsense"}, false},
		{[]string{"fail-cgroupv1=false"}, true},
		{[]string{"--fail-cgroupv1=false"}, true},
		{[]string{"fail-cgroupv1=false", "fail-cgroupv1=true"}, false},
	} {
		if got := CgroupV1Allowed(test.args); got != test.want {
			t.Errorf("%v: %v, want %v", test.args, got, test.want)
		}
	}
}
