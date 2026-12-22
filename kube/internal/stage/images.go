package stage

import (
	"fmt"
	"strings"

	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/scripts/airgap"
)

// imageRef is the pinned reference for repo, prefixed when registry is set.
// repo is the repository path without a registry, such as coredns/coredns.
func imageRef(registry, repo string) (string, error) {
	var match string
	for _, ref := range airgap.Images() {
		name, _, _ := strings.Cut(ref, "@")
		got, _, ok := strings.Cut(name, ":")
		if !ok {
			continue
		}
		if got != repo && !strings.HasSuffix(got, "/"+repo) {
			continue
		}
		if match != "" && match != ref {
			return "", fmt.Errorf("more than one pinned image matches %s", repo)
		}
		match = ref
	}
	if match == "" {
		return "", fmt.Errorf("pinned image %s is not on the list", repo)
	}
	return airgap.Resolve(registry, match), nil
}

// imageAddons are the addons that run an image, by repository path. An image
// that is not listed here is needed by every node.
var imageAddons = map[string][]string{
	"coredns/coredns":                       {"coredns"},
	"rancher/local-path-provisioner":        {"local-storage"},
	"library/busybox":                       {"local-storage"},
	"metrics-server/metrics-server":         {"metrics-server"},
	"library/traefik":                       {"traefik"},
	"rancher/klipper-helm":                  {"traefik", "gateway-api-crd", "cert-manager"},
	"jetstack/cert-manager-controller":      {"cert-manager"},
	"jetstack/cert-manager-webhook":         {"cert-manager"},
	"jetstack/cert-manager-cainjector":      {"cert-manager"},
	"jetstack/cert-manager-startupapicheck": {"cert-manager"},
	"jetstack/cert-manager-acmesolver":      {"cert-manager"},
}

// chartAddons are installed by the Helm controller.
var chartAddons = map[string]bool{"traefik": true, "gateway-api-crd": true, "cert-manager": true}

// Images are the pinned images the enabled addons run, plus the pause image.
func Images(srv config.Server) []string {
	out := []string{}
	for _, ref := range airgap.ImagesFor(stageArch) {
		if imageNeeded(srv, ref) {
			out = append(out, ref)
		}
	}
	return out
}

func imageNeeded(srv config.Server, ref string) bool {
	name, _, _ := strings.Cut(ref, "@")
	repo := name[:max(strings.LastIndex(name, ":"), 0)]
	for path, addons := range imageAddons {
		if !strings.HasSuffix(repo, "/"+path) {
			continue
		}
		for _, addon := range addons {
			noHelm := chartAddons[addon] && srv.DisableHelmController
			if !noHelm && !addonOff(srv.Disable, addon) {
				return true
			}
		}
		return false
	}
	return true
}
