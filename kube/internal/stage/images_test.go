package stage

import (
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/scripts/airgap"
)

func TestImagesFollowEnabledAddons(t *testing.T) {
	orig := stageArch
	t.Cleanup(func() { stageArch = orig })
	stageArch = "arm64"
	for _, tc := range []struct {
		name    string
		disable []string
		noHelm  bool
		want    string
	}{
		{name: "default", want: "pause coredns local-path-provisioner busybox metrics-server traefik klipper-helm cert-manager-controller cert-manager-webhook cert-manager-cainjector cert-manager-startupapicheck cert-manager-acmesolver"},
		{name: "charts off", disable: []string{"traefik", "cert-manager", "gateway-api-crd", "metrics-server"}, want: "pause coredns local-path-provisioner busybox"},
		{name: "gateway chart only", disable: []string{"traefik", "cert-manager", "metrics-server"}, want: "pause coredns local-path-provisioner busybox klipper-helm"},
		{name: "helm controller off", noHelm: true, want: "pause coredns local-path-provisioner busybox metrics-server"},
		{name: "no storage or dns", disable: []string{"coredns", "local-storage"}, noHelm: true, want: "pause metrics-server"},
	} {
		srv := config.Defaults()
		srv.Disable = tc.disable
		srv.DisableHelmController = tc.noHelm
		var got []string
		for _, ref := range Images(srv) {
			got = append(got, repoName(ref))
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// Every image except pause belongs to an addon, so a new one is not
// downloaded by every node unnoticed.
func TestEveryPinnedImageHasAnAddon(t *testing.T) {
	srv := config.Defaults()
	srv.Disable = []string{"coredns", "local-storage", "metrics-server", "traefik", "gateway-api-crd", "cert-manager"}
	for _, ref := range Images(srv) {
		if repoName(ref) != "pause" {
			t.Errorf("%s has no addon", ref)
		}
	}
	if len(airgap.Images()) != len(imageAddons)+1 {
		t.Fatalf("%d images, %d with addons", len(airgap.Images()), len(imageAddons))
	}
}

func repoName(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	name = name[strings.LastIndex(name, "/")+1:]
	name, _, _ = strings.Cut(name, ":")
	return name
}
