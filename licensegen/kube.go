package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Datasance/license-gen/gomod"
	"github.com/Datasance/license-gen/sbom"
)

const (
	containerdModule = "github.com/containerd/containerd/v2"
	sqliteModule     = "github.com/mattn/go-sqlite3"

	// closureImages marks the container images. No binary contains them.
	closureImages = "images"
)

// kubeFatTags and kubeThinTags are the build tags of kube/scripts/build.sh.
const (
	kubeFatTags  = "netgo,osusergo,static_build,urfave_cli_no_docs,sqlite_omit_load_extension,apparmor,seccomp"
	kubeThinTags = "urfave_cli_no_docs"
)

func kubeInventory(repo string, archs []string) ([]Component, Component, error) {
	fail := func(err error) ([]Component, Component, error) { return nil, Component{}, err }
	pins, err := parsePins(repo + "/scripts/version.sh")
	if err != nil {
		return fail(err)
	}
	// A Go workspace would change the build list.
	if err := os.Setenv("GOWORK", "off"); err != nil {
		return fail(err)
	}
	comps, err := gomod.Collect(repo, []gomod.Set{{Dir: "kube", Required: kubeClosures(archs), Tests: kubeTestClosures()}},
		gomod.Options{PropPrefix: propPrefix, Skip: []string{mainModule}})
	if err != nil {
		return fail(err)
	}
	if err := addSuffixedLicenses(filepath.Join(repo, "kube"), comps); err != nil {
		return fail(err)
	}
	gpl, err := readNotice(repo, "gpl-2.0.txt")
	if err != nil {
		return fail(err)
	}
	goLicense, err := readNotice(repo, "go-bsd.txt")
	if err != nil {
		return fail(err)
	}
	sqlite, err := kubeSQLite(repo, comps)
	if err != nil {
		return fail(err)
	}
	comps = append(comps, sqlite)

	shimSource, err := edgeletShim(repo)
	if err != nil {
		return fail(err)
	}
	embedded := embedComponents(pins, shimSource, "bin/busybox, bin/ip, bin/ipset, and bin/aux", gpl)
	var roots []string
	for _, c := range embedded {
		if strings.HasPrefix(c.Ref, "pkg:generic/k3s-root@") {
			roots = append(roots, c.Ref)
		}
	}
	comps = append(comps, embedded...)
	comps = append(comps,
		containedProject("ipset", "GPL-2.0-only", gpl, roots, "bin/ipset, staged as bin/aux/ipset. k3s-root enables BR2_PACKAGE_IPSET."),
		goComponent(pins, goLicense))

	clibs, err := cLibraryComponents(repo, pins)
	if err != nil {
		return fail(err)
	}
	comps = append(comps, clibs...)
	charts, err := chartComponents(repo)
	if err != nil {
		return fail(err)
	}
	comps = append(comps, charts...)

	refs, err := readLines(filepath.Join(repo, "kube", "scripts", "airgap", "image-list.txt"))
	if err != nil {
		return fail(err)
	}
	images, err := imageComponents(refs)
	if err != nil {
		return fail(err)
	}
	comps = append(comps, images...)
	sortComponents(comps)

	subject := Component{
		Ref:     "pkg:golang/github.com/eclipse-iofog/edgelet-kube",
		Type:    "application",
		Name:    "edgelet-kube",
		Version: "NOASSERTION",
		PURL:    "pkg:golang/github.com/eclipse-iofog/edgelet-kube",
		Scope:   scopeRequired,
		License: "NOASSERTION",
		Note:    "Source tree of edgelet-kube. This document does not describe one built binary. Edgelet has its own SBOM in the repository root.",
	}
	return comps, subject, nil
}

// addSuffixedLicenses fills in shipped modules whose only license file has a
// suffix that license-gen does not read, such as LICENSE.MIT.
func addSuffixedLicenses(dir string, comps []Component) error {
	for i, c := range comps {
		if c.Scope != scopeRequired || c.LicenseText != "" {
			continue
		}
		modDir, err := gomod.Dir(dir, c.Name, c.Version)
		if err != nil {
			return err
		}
		files, err := filepath.Glob(filepath.Join(modDir, "LICENSE.*"))
		if err != nil {
			return err
		}
		if len(files) != 1 {
			return fmt.Errorf("no license text for %s@%s", c.Name, c.Version)
		}
		raw, err := os.ReadFile(files[0])
		if err != nil {
			return err
		}
		comps[i].LicenseText = normalizeNewlines(string(raw))
		comps[i].License = detectLicense(comps[i].LicenseText)
	}
	return nil
}

// kubeClosures are the two programs of kube/scripts/build.sh. Some modules are
// compiled for some architectures only.
func kubeClosures(archs []string) []gomod.Closure {
	var out []gomod.Closure
	for _, arch := range archs {
		env := []string{"GOOS=linux", "GOARCH=" + arch}
		if arch == "arm" {
			env = append(env, "GOARM=7")
		}
		out = append(out,
			gomod.Closure{
				Name: "linux-fat",
				Env:  append([]string{"CGO_ENABLED=1", "GOFLAGS=-mod=readonly -tags=" + kubeFatTags}, env...),
				Pkgs: []string{"./cmd/edgelet-kube-server"},
			},
			gomod.Closure{
				Name: "linux-thin",
				Env:  append([]string{"CGO_ENABLED=0", "GOFLAGS=-mod=readonly -tags=" + kubeThinTags}, env...),
				Pkgs: []string{"./cmd/edgelet-kube"},
				// The embedded bundle is missing until the binary is built.
				AllowErrors: true,
			})
	}
	return out
}

func kubeTestClosures() []gomod.Closure {
	return []gomod.Closure{
		{Name: "test-linux", Env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./..."}, Test: true, AllowErrors: true},
		{Name: "test-linux-cgo", Env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, Pkgs: []string{"./..."}, Test: true, AllowErrors: true},
	}
}

var sqliteVersionRE = regexp.MustCompile(`(?m)^#define SQLITE_VERSION\s+"([^"]+)"`)

// kubeSQLite is the SQLite C source inside the go-sqlite3 module.
func kubeSQLite(repo string, comps []Component) (Component, error) {
	for _, c := range comps {
		if c.Name != sqliteModule {
			continue
		}
		dir, err := gomod.Dir(filepath.Join(repo, "kube"), c.Name, c.Version)
		if err != nil {
			return Component{}, err
		}
		header, err := os.ReadFile(filepath.Join(dir, "sqlite3-binding.h"))
		if err != nil {
			return Component{}, err
		}
		m := sqliteVersionRE.FindSubmatch(header)
		if m == nil {
			return Component{}, fmt.Errorf("no SQLITE_VERSION in %s@%s", c.Name, c.Version)
		}
		text, err := readNotice(repo, "sqlite.txt")
		if err != nil {
			return Component{}, err
		}
		ref := "pkg:generic/sqlite@" + string(m[1])
		return Component{
			Ref:         ref,
			Type:        "library",
			Name:        "SQLite",
			Version:     string(m[1]),
			PURL:        ref,
			Scope:       c.Scope,
			License:     "LicenseRef-SQLite-PublicDomain",
			LicenseText: text,
			Closures:    append([]string(nil), c.Closures...),
			Relation:    relContains,
			ContainedBy: c.Ref,
			Props:       []Prop{prop("edgelet:contained-by", c.Ref)},
			Note:        "C source compiled inside " + sqliteModule + ". The version is SQLITE_VERSION in that module, which go list does not report.",
		}, nil
	}
	return Component{}, fmt.Errorf("%s is not in the build list", sqliteModule)
}

// edgeletShim is the containerd module of the Edgelet go.mod. scripts/download
// takes the source of containerd-shim-runc-v2 from it, also for edgelet-kube.
func edgeletShim(repo string) (shim, error) {
	cmd := exec.Command("go", "list", "-mod=readonly", "-m", "-f",
		"{{if .Replace}}{{.Replace.Path}} {{.Replace.Version}}{{else}}{{.Path}} {{.Version}}{{end}}", containerdModule)
	cmd.Dir = repo
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil {
		return shim{}, fmt.Errorf("containerd version in go.mod: %w", err)
	}
	modPath, version, ok := strings.Cut(strings.TrimSpace(string(raw)), " ")
	if !ok || version == "" {
		return shim{}, fmt.Errorf("containerd version in go.mod: got %q", raw)
	}
	return shim{
		path:    modPath,
		version: version,
		note:    "Separate ELF. Its containerd version comes from the go.mod in the repository root, not from kube/go.mod.",
	}, nil
}

// chartComponents are the Helm charts that the server embeds.
func chartComponents(repo string) ([]Component, error) {
	dir := filepath.Join(repo, "kube", "internal", "charts")
	files, err := filepath.Glob(filepath.Join(dir, "*.tgz"))
	if err != nil {
		return nil, err
	}
	pins, err := readLines(filepath.Join(repo, "kube", "scripts", "airgap", "pins.txt"))
	if err != nil {
		return nil, err
	}
	var out []Component
	for _, line := range pins {
		name, version, _ := strings.Cut(line, " ")
		file := name + "-" + version + ".tgz"
		sum, err := hashFile(filepath.Join(dir, file))
		if errors.Is(err, os.ErrNotExist) {
			continue // The Kubernetes and CRI pins are not charts.
		}
		if err != nil {
			return nil, err
		}
		text, err := chartLicense(filepath.Join(dir, file))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		ref := "pkg:generic/" + name + "-chart@" + url.QueryEscape(version)
		out = append(out, Component{
			Ref:         ref,
			Type:        "file",
			Name:        name + " (Helm chart)",
			Version:     version,
			PURL:        ref,
			Scope:       scopeRequired,
			License:     "Apache-2.0",
			LicenseText: text,
			Closures:    []string{"linux-fat"},
			Hashes:      []Hash{{Alg: "SHA-256", Content: sum}},
			Relation:    relContains,
			Note:        "Embedded in the server as kube/internal/charts/" + file + ". The images it installs are separate components.",
		})
	}
	if len(out) != len(files) {
		return nil, fmt.Errorf("%d of the %d charts in %s are in pins.txt", len(out), len(files), dir)
	}
	return out, nil
}

// chartLicense returns the LICENSE file at the top of a chart, or "".
func chartLicense(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if ok, _ := path.Match("*/LICENSE", hdr.Name); ok {
			raw, err := io.ReadAll(tr)
			return normalizeNewlines(string(raw)), err
		}
	}
}

var imageRE = regexp.MustCompile(`^([^@\s]+/([^/@:\s]+)):([^:/@\s]+)@sha256:([0-9a-f]{64})$`)

// imageComponents are container images. Every reference needs a tag and a digest.
func imageComponents(refs []string) ([]Component, error) {
	var out []Component
	for _, image := range refs {
		m := imageRE.FindStringSubmatch(image)
		if m == nil {
			return nil, fmt.Errorf("image %q is not <repository>:<tag>@sha256:<digest>", image)
		}
		ref := fmt.Sprintf("pkg:oci/%s@sha256:%s?repository_url=%s&tag=%s", m[2], m[4], m[1], m[3])
		out = append(out, Component{
			Ref:      ref,
			Type:     "container",
			Name:     m[1],
			Version:  m[3],
			PURL:     ref,
			Scope:    scopeRequired,
			License:  "NOASSERTION",
			Closures: []string{closureImages},
			Hashes:   []Hash{{Alg: "SHA-256", Content: m[4]}},
			Relation: relDepends,
			Props:    []Prop{prop("edgelet:image", image)},
			Note:     "The hash is the digest of the pinned image index, which covers all architectures. The programs inside the image and their licenses are not listed here.",
		})
	}
	return out, nil
}

// writeArchive writes the CycloneDX and SPDX files of an airgap image archive.
// imageFile lists the references that the archive holds.
func writeArchive(p product, archive, imageFile, version, outDir string) error {
	base := filepath.Base(archive)
	arch, isTar := strings.CutSuffix(base, ".tar.zst")
	arch, ok := strings.CutPrefix(arch, p.name+"-airgap-images-")
	if !ok || !isTar || arch == "" {
		return fmt.Errorf("unrecognized archive name %s", base)
	}
	if imageFile == "" {
		return errors.New("-images is required with -archive")
	}
	refs, err := readLines(imageFile)
	if err != nil {
		return err
	}
	if len(refs) == 0 {
		return fmt.Errorf("%s lists no images", imageFile)
	}
	comps, err := imageComponents(refs)
	if err != nil {
		return err
	}
	for i := range comps {
		comps[i].Relation = relContains
		comps[i].Note += " The archive holds the linux/" + arch + " image of that index."
	}
	sortComponents(comps)
	sum, err := hashFile(archive)
	if err != nil {
		return err
	}
	ref := fmt.Sprintf("pkg:generic/%s-airgap-images@%s?arch=%s&os=linux", p.name, url.QueryEscape(version), arch)
	subject := Component{
		Ref:     ref,
		Type:    "file",
		Name:    p.name + "-airgap-images",
		Version: version,
		PURL:    ref,
		Scope:   scopeRequired,
		License: "NOASSERTION",
		Hashes:  []Hash{{Alg: "SHA-256", Content: sum}},
		Props:   []Prop{prop("edgelet:os", "linux"), prop("edgelet:arch", arch)},
		Note:    "This document lists the container images in one published archive.",
	}
	return writeArtifactDocs(p, subject, comps, archive, outDir)
}

// readLines returns the lines of a file without blank lines and comments.
func readLines(file string) ([]string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out, nil
}

// kubeDoc is the SBOM document for subject and comps, with the edgelet-kube prose.
func kubeDoc(subject Component, comps []Component) sbom.Doc {
	var images []string
	for _, c := range comps {
		if image := propValue(c, "edgelet:image"); image != "" {
			images = append(images, "- `"+image+"`")
		}
	}
	return sbom.Doc{
		Subject:    subject,
		Components: comps,
		Namespace:  "https://github.com/eclipse-iofog/edgelet/kube/sbom/",
		PropPrefix: propPrefix,
		Text: sbom.Text{
			Generator: "licensegen",
			Intro: []string{
				"This file covers **edgelet-kube**. Edgelet, the node agent, is a separate Go module with releases of its own, and its SBOM is in [`SBOM.md`](../SBOM.md) in the repository root.",
				"It describes the **source tree**: which components this commit links and embeds, at which versions, under which licenses. It is not the SBOM of a built binary. A release has one CycloneDX file and one SPDX file beside each `edgelet-kube-linux-<arch>` binary, with the hash of the binary and of each embedded file. It also has both files beside each `edgelet-kube-airgap-images-<arch>.tar.zst` archive, with the images in it.",
				"`sbom.cdx.json` and `sbom.spdx.json` list required and optional components that have a version. They omit excluded modules, which are not compiled into a shipped binary. They also omit contained parts that have no upstream version of their own, or whose version depends on the build host: the programs of the pinned k3s-root tarball (BusyBox, iproute2, iptables, ipset, nftables, ebtables, and util-linux) and the C libraries in crun and the server. Those stay in the inventory below and in `LICENSE-3RD-PARTY.md`.",
			},
			Scopes: map[string]string{
				scopeRequired: "Linked into a shipped binary, staged into the embed bundle, or a container image of the add-ons",
				scopeOptional: "Compiled into tests only",
				scopeExcluded: "Present in `go list -m all` and compiled into nothing here",
			},
			Sections: []sbom.Section{
				{
					Title: "Embed bundle",
					Paragraphs: []string{
						"The `edgelet-kube` binary embeds one zstd bundle. The bundle contains the server (`linux-fat` in the inventory), `containerd-shim-runc-v2`, crun, the CNI multicall, and a staged subset of k3s-root (`bin/busybox`, `bin/ip`, `bin/ipset`, `bin/aux`). SQLite and the Helm charts are inside the server. The bundle holds no container image.",
						cLibraryNote,
						"k3s-root hashes in this document are the upstream tarball pins from `scripts/version.sh`. They are not hashes of the staged subset. The k3s-root source repository is Apache-2.0 for its build scripts and Buildroot config. That license does not cover the programs in the tarball; those are the GPL components listed above.",
						"Corresponding source for GPL binaries: [crun](https://github.com/containers/crun) at the pinned tag, and [k3s-root](https://github.com/k3s-io/k3s-root) at the pinned tag (buildroot config in that tag builds BusyBox, iproute2, iptables, ipset, nftables, ebtables, and util-linux).",
					},
				},
				{
					Title: "Container images",
					Paragraphs: []string{
						"The add-ons run these images. A node downloads them, or gets them from the image archive of its architecture. The riscv64 archive has no metrics-server and cert-manager images.",
						strings.Join(images, "\n"),
					},
				},
			},
			NotClaimed: []string{
				"No hash of a built `edgelet-kube` binary. That hash is on the release SBOM.",
				"No list of the programs inside the container images, and no license for them.",
				"No version of the C libraries of the build host. The release SBOM has the versions that a binary was built with.",
				"No list of the libraries that the k3s-root programs were built with.",
				"No entry for the Edgelet packages from this repository that edgelet-kube links. Third-party modules they use are in the inventory.",
				"No file-level analysis of Go module contents. SPDX `filesAnalyzed` is false.",
				"The subject version is `NOASSERTION` because this file describes the tree, not a release tag.",
				"Timestamps are the Unix epoch so a regeneration of an unchanged tree is byte-identical.",
			},
			NoticesIntro: []string{
				"This file covers edgelet-kube. It is the license text for components in `SBOM.md` beside it. A release has it as `edgelet-kube-LICENSE-3RD-PARTY.md`. The notices of Edgelet are in `LICENSE-3RD-PARTY.md` in the repository root.",
				"GPL components are BusyBox, iproute2, iptables, ipset, nftables, ebtables, util-linux (staged from the pinned k3s-root tag), and crun (pinned tag). Their corresponding source is the k3s-root tag and the crun tag named in `SBOM.md`.",
				cLibrarySource,
			},
		},
	}
}
