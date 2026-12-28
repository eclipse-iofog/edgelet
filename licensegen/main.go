package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Datasance/license-gen/sbom"
)

func main() {
	name := flag.String("product", edgelet.name, "product to describe: edgelet or edgelet-kube")
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail if the committed documents of the product differ")
	release := flag.Bool("release", false, "write a per-binary SBOM")
	binary := flag.String("binary", "", "path to a built binary of the product")
	stage := flag.String("stage", "", "embed stage directory (Linux release SBOMs)")
	archive := flag.String("archive", "", "path to an airgap image archive; writes its SBOM instead of a per-binary one")
	images := flag.String("images", "", "file with the image references in -archive, one per line")
	version := flag.String("version", "dev", "release version stamped into a release SBOM")
	outDir := flag.String("out", "", "directory for release SBOM files (default: beside the binary or archive)")
	flag.Parse()

	if *check && *release {
		fmt.Fprintln(os.Stderr, "-check and -release are different documents")
		os.Exit(2)
	}
	repo, err := filepath.Abs(*root)
	if err != nil {
		fail(err)
	}
	p, err := productNamed(*name)
	if err != nil {
		fail(err)
	}
	if *release {
		if *archive != "" {
			err = writeArchive(p, *archive, *images, *version, *outDir)
		} else {
			err = writeRelease(p, repo, *binary, *stage, *version, *outDir)
		}
		if err != nil {
			fail(err)
		}
		return
	}
	comps, subject, err := p.inventory(repo, linuxArchs)
	if err != nil {
		fail(err)
	}
	dir := filepath.Join(repo, p.dir)
	files, err := sourceDocuments(p, subject, comps)
	if err != nil {
		fail(err)
	}
	if *check {
		if err := checkFiles(dir, files); err != nil {
			fail(err)
		}
		fmt.Println(p.name + ": sbom check passed")
		return
	}
	if err := writeFiles(dir, files); err != nil {
		fail(err)
	}
	fmt.Println(p.name + ": wrote SBOM.md, LICENSE-3RD-PARTY.md, sbom.cdx.json, sbom.spdx.json")
}

func sourceDocuments(p product, subject Component, comps []Component) (map[string][]byte, error) {
	return sbom.RootDocuments(p.doc(subject, comps))
}

func writeRelease(p product, repo, binary, stage, version, outDir string) error {
	if binary == "" {
		return fmt.Errorf("-binary is required")
	}
	info, err := os.Stat(binary)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", binary)
	}
	osName, arch, err := artifactName(p, binary)
	if err != nil {
		return err
	}
	sum, err := hashFile(binary)
	if err != nil {
		return err
	}
	comps, _, err := p.inventory(repo, []string{arch})
	if err != nil {
		return err
	}
	subject, selected, err := selectArtifact(p, comps, osName, arch, version, sum)
	if err != nil {
		return err
	}
	if osName == "linux" {
		if stage == "" {
			return fmt.Errorf("-stage is required for a Linux release SBOM")
		}
		selected, err = applyStage(p, selected, stage, version, arch)
		if err != nil {
			return err
		}
		selected, err = applyCLibraries(p, selected, filepath.Join(repo, "build", "c-libraries.txt"), version, arch)
		if err != nil {
			return err
		}
	}
	return writeArtifactDocs(p, subject, selected, binary, outDir)
}

// writeArtifactDocs writes the CycloneDX and SPDX files of one release file.
func writeArtifactDocs(p product, subject Component, comps []Component, artifact, outDir string) error {
	cdx, err := sbom.RenderCDX(p.doc(subject, comps))
	if err != nil {
		return err
	}
	spdx, err := sbom.RenderSPDX(p.doc(subject, comps))
	if err != nil {
		return err
	}
	if outDir == "" {
		outDir = filepath.Dir(artifact)
	}
	base := filepath.Base(artifact)
	files := map[string][]byte{
		base + ".cdx.json":  cdx,
		base + ".spdx.json": spdx,
	}
	return writeFiles(outDir, files)
}

func writeFiles(dir string, files map[string][]byte) error { return sbom.WriteFiles(dir, files) }

func checkFiles(dir string, files map[string][]byte) error { return sbom.CheckFiles(dir, files) }

func fail(err error) {
	fmt.Fprintf(os.Stderr, "licensegen: %v\n", err)
	os.Exit(1)
}
