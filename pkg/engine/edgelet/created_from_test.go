package edgelet

import (
	"reflect"
	"testing"
)

func TestCreatedFrom(t *testing.T) {
	// node-03, 2026-10-20: two indexes of fleet-app:1.0 over one platform
	// manifest, differing only in the provenance attestation.
	local := []localImage{
		{target: "sha256:old-index", config: "sha256:cfg"},
		{target: "sha256:new-index", config: "sha256:cfg"},
		{target: "sha256:other", config: "sha256:cfg-other"},
	}
	for _, c := range []struct {
		name string
		ref  string
		want []string
	}{
		{"reported by an older index of the same image", "repo@sha256:old-index", []string{"sha256:old-index", "sha256:new-index"}},
		{"reported by its config", "sha256:cfg", []string{"sha256:old-index", "sha256:new-index"}},
		{"a different image stays different", "repo@sha256:other", []string{"sha256:other"}},
		{"a digest not in the store is only itself", "repo@sha256:gone", []string{"sha256:gone"}},
		{"a config not in the store is nothing", "sha256:nope", nil},
	} {
		if got := createdFrom(c.ref, local); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestEnvDiffNamesOnly(t *testing.T) {
	got := envDiff([]string{"A=1", "B=2", "SECRET=old"}, []string{"A=1", "SECRET=new", "C=3"})
	if got != "missing [C] changed [SECRET]" {
		t.Fatalf("envDiff = %q", got)
	}
	if envDiff([]string{"A=1", "X=9"}, []string{"A=1"}) != "" {
		t.Fatal("an extra variable in the container is not a drift")
	}
}
