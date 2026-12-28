package main

import "github.com/Datasance/license-gen/sbom"

// edgeletDoc is the SBOM document for subject and comps, with the edgelet prose.
func edgeletDoc(subject Component, comps []Component) sbom.Doc {
	return sbom.Doc{
		Subject:    subject,
		Components: comps,
		Namespace:  "https://github.com/eclipse-iofog/edgelet/sbom/",
		PropPrefix: propPrefix,
		Text: sbom.Text{
			Generator: "licensegen",
			Intro: []string{
				"This file covers **Edgelet**, the node agent. edgelet-kube is a separate Go module with releases of its own, and its SBOM is in [`kube/SBOM.md`](kube/SBOM.md).",
				"This file describes the **source tree**: which components this commit links and embeds, at which versions, under which licenses. It is not the SBOM of a built binary. GitHub Releases ship one CycloneDX file and one SPDX file beside each `edgelet-<os>-<arch>` binary. Those files add the binary hash and, on Linux, the staged embed file hashes.",
				"`sbom.cdx.json` and `sbom.spdx.json` list required and optional components that have a version. They omit excluded modules, which are not compiled into a shipped binary. They also omit contained parts that have no upstream version of their own, or whose version depends on the build host: the programs of the pinned k3s-root tarball (BusyBox, iproute2, iptables, nftables, ebtables, and util-linux) and the C libraries in crun and the fat runtime. Those stay in the inventory below and in `LICENSE-3RD-PARTY.md`.",
				"Container image attestations are not in this document.",
			},
			Scopes: map[string]string{
				scopeRequired: "Linked into a shipped binary, or staged into the Linux embed bundle",
				scopeOptional: "Compiled into tests only",
				scopeExcluded: "Present in `go list -m all` and compiled into nothing here",
			},
			Sections: []sbom.Section{{
				Title: "Embed bundle",
				Paragraphs: []string{
					"Linux thin binaries embed one zstd bundle. The bundle contains the fat runtime, `containerd-shim-runc-v2`, crun, the CNI multicall, a staged subset of k3s-root (`bin/busybox`, `bin/ip`, `bin/aux`), and `images/pause.tar.gz`. SQLite is linked into that fat runtime and into the desktop binaries. The Linux thin ELF does not link it.",
					cLibraryNote,
					"k3s-root hashes in this document are the upstream tarball pins from `scripts/version.sh`. They are not hashes of the staged subset. The k3s-root source repository is Apache-2.0 for its build scripts and Buildroot config. That license does not cover the programs in the tarball; those are the GPL components listed above. The pause hash is the multi-arch image index digest. The archive is retagged `portainer/pause:latest` so the CRI sandbox ref stays stable. The pause binary is Kubernetes `build/pause/linux/pause.c`, which is Apache-2.0. portainer/kubesolo compiles that source; the MIT license of the kubesolo repository does not cover the image.",
					"Corresponding source for GPL binaries: [crun](https://github.com/containers/crun) at the pinned tag, and [k3s-root](https://github.com/k3s-io/k3s-root) at the pinned tag (buildroot config in that tag builds BusyBox, iproute2, iptables, nftables, ebtables, and util-linux).",
				},
			}},
			NotClaimed: []string{
				"No hash of a built `edgelet` binary. That hash is on the release SBOM.",
				"No version of the C libraries of the build host. The release SBOM has the versions that a binary was built with.",
				"No list of the libraries that the k3s-root programs were built with.",
				"No file-level analysis of Go module contents. SPDX `filesAnalyzed` is false.",
				"The subject version is `NOASSERTION` because this file describes the tree, not a release tag.",
				"Timestamps are the Unix epoch so a regeneration of an unchanged tree is byte-identical.",
			},
			NoticesIntro: []string{
				"This file covers Edgelet. The notices of edgelet-kube are in `kube/LICENSE-3RD-PARTY.md`.",
				"This file is the license text for components in `SBOM.md`. A GitHub Release copies it next to the binaries.",
				"GPL components are BusyBox, iproute2, iptables, nftables, ebtables, util-linux (staged from the pinned k3s-root tag), and crun (pinned tag). Their corresponding source is the k3s-root tag and the crun tag named in `SBOM.md`.",
				cLibrarySource,
			},
		},
	}
}
