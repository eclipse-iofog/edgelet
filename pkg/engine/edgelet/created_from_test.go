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
