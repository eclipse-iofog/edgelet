package cgroup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLeaveRoot(t *testing.T) {
	for name, test := range map[string]struct {
		self, want string
	}{
		"root":    {"0::/\n", "/edgelet-kube"},
		"service": {"0::/openrc.edgelet-kube\n", ""},
		"v1":      {"5:memory:/\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			self := filepath.Join(dir, "self")
			if err := os.WriteFile(self, []byte(test.self), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := leaveRoot(dir, self, 42)
			if err != nil || got != test.want {
				t.Fatalf("got %q, %v", got, err)
			}
			body, err := os.ReadFile(filepath.Join(dir, "edgelet-kube", "cgroup.procs"))
			if test.want == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("cgroup was created: %v", err)
				}
				return
			}
			if err != nil || string(body) != "42" {
				t.Fatalf("procs %q, %v", body, err)
			}
		})
	}
}
