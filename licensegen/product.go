package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Datasance/license-gen/sbom"
)

// linuxArchs are the Linux architectures that both products are released for.
var linuxArchs = []string{"amd64", "arm64", "arm", "riscv64"}

// product is one of the two programs in this repository. Each has its own Go
// module, releases and SBOM documents.
type product struct {
	// name is the program name, and the start of its release file names.
	name string
	// dir holds the source SBOM documents, relative to the repository root.
	dir string
	// inventory returns the components and the subject of the source tree.
	// The Linux modules are those that at least one of archs compiles.
	inventory func(repo string, archs []string) ([]Component, Component, error)
	doc       func(subject Component, comps []Component) sbom.Doc
	// stageFiles returns the SHA-256 of each file and the target of each
	// symlink in the bin directory of an embed stage.
	stageFiles func(stage string) (sums, links map[string]string, err error)
	// staged maps component names to their file in the bin directory.
	staged map[string]string
	// pauseInBundle is set when the embed bundle carries the pause image.
	pauseInBundle bool
	fatPackage    string
}

var edgelet = product{
	name:       "edgelet",
	inventory:  edgeletInventory,
	doc:        edgeletDoc,
	stageFiles: listedStage,
	staged: map[string]string{
		"crun":                    "crun",
		"cni-plugins":             "cni",
		"containerd-shim-runc-v2": "containerd-shim-runc-v2",
		"busybox":                 "busybox",
		"iproute2":                "ip",
	},
	pauseInBundle: true,
	fatPackage:    "cmd/edgelet-server",
}

var edgeletKube = product{
	name:       "edgelet-kube",
	dir:        "kube",
	inventory:  kubeInventory,
	doc:        kubeDoc,
	stageFiles: walkStage,
	staged: map[string]string{
		"crun":                    "crun",
		"cni-plugins":             "cni",
		"containerd-shim-runc-v2": "containerd-shim-runc-v2",
		"busybox":                 "busybox",
		"iproute2":                "ip",
		"ipset":                   "aux/ipset",
	},
	fatPackage: "kube/cmd/edgelet-kube-server",
}

func productNamed(name string) (product, error) {
	for _, p := range []product{edgelet, edgeletKube} {
		if p.name == name {
			return p, nil
		}
	}
	return product{}, fmt.Errorf("unknown product %q", name)
}

// listedStage reads the lists that scripts/package-data writes into the stage.
func listedStage(stage string) (sums, links map[string]string, err error) {
	sums, err = readSums(filepath.Join(stage, "bin", ".sha256sums"))
	if err != nil {
		return nil, nil, err
	}
	links, err = readLinks(filepath.Join(stage, "bin", ".links"))
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	return sums, links, nil
}

// walkStage hashes the files of a stage that has no such lists.
func walkStage(stage string) (sums, links map[string]string, err error) {
	bin := filepath.Join(stage, "bin")
	sums, links = map[string]string{}, map[string]string{}
	err = filepath.WalkDir(bin, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(bin, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if d.Type()&os.ModeSymlink != 0 {
			links[name], err = os.Readlink(path)
			return err
		}
		sums[name], err = hashFile(path)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return sums, links, nil
}
