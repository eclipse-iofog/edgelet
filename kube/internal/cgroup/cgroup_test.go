package cgroup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetect(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "system")
	if err := os.Mkdir(present, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(present, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]Driver{
		present:                       Systemd,
		filepath.Join(dir, "missing"): Cgroupfs,
		file:                          Cgroupfs,
		link:                          Cgroupfs,
	} {
		got, reason := detect(path)
		if got != want {
			t.Errorf("%s: driver %s, want %s", path, got, want)
		}
		if !strings.Contains(reason, path) {
			t.Errorf("%s: reason %q", path, reason)
		}
	}
}

func TestParse(t *testing.T) {
	for _, want := range []Driver{Systemd, Cgroupfs} {
		got, err := Parse(string(want))
		if err != nil || got != want {
			t.Fatalf("%s: %s %v", want, got, err)
		}
	}
	for _, name := range []string{"", "none", "Systemd"} {
		if _, err := Parse(name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestCheckHost(t *testing.T) {
	tests := []struct {
		name        string
		driver      Driver
		kind        mountKind
		controllers string
		want        []string
		notV2       bool
	}{
		{name: "v2", driver: Cgroupfs, kind: mountV2, controllers: "cpuset cpu io memory hugetlb pids rdma\n"},
		{name: "v2 systemd", driver: Systemd, kind: mountV2, controllers: "cpuset cpu memory pids"},
		{name: "unmounted", driver: Cgroupfs, kind: mountNone, want: []string{"no cgroup filesystem", "rc-update add cgroups sysinit"}},
		{name: "unmounted systemd", driver: Systemd, kind: mountNone, want: []string{"no cgroup filesystem", "systemd mounts it"}},
		{name: "v1", driver: Cgroupfs, kind: mountOther, want: []string{"cgroup v2", `rc_cgroup_mode="unified"`}, notV2: true},
		{name: "v1 systemd", driver: Systemd, kind: mountOther, want: []string{"systemd.unified_cgroup_hierarchy=1"}, notV2: true},
		{name: "missing", driver: Cgroupfs, kind: mountV2, controllers: "cpuset cpu io", want: []string{"memory, pids", "cgroup_enable=memory"}},
		// cpuset does not count as cpu.
		{name: "whole names", driver: Cgroupfs, kind: mountV2, controllers: "cpuset memory pids", want: []string{"controllers cpu are"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte(test.controllers), 0o600); err != nil {
				t.Fatal(err)
			}
			err := checkHost(test.driver, root, test.kind)
			if len(test.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted the host")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q misses %q", err, want)
				}
			}
			if errors.Is(err, ErrNotV2) != test.notV2 {
				t.Errorf("ErrNotV2 in %q: want %v", err, test.notV2)
			}
		})
	}
}
