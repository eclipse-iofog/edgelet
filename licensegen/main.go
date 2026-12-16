package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Datasance/license-gen/sbom"
)

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail if committed root documents differ")
	release := flag.Bool("release", false, "write a per-binary SBOM")
	binary := flag.String("binary", "", "path to a built edgelet binary")
	stage := flag.String("stage", "", "embed stage directory (Linux release SBOMs)")
	version := flag.String("version", "dev", "release version stamped into a per-binary SBOM")
	outDir := flag.String("out", "", "directory for per-binary SBOM files (default: beside the binary)")
	flag.Parse()

	if *check && *release {
		fmt.Fprintln(os.Stderr, "-check and -release are different documents")
		os.Exit(2)
	}
	repo, err := filepath.Abs(*root)
	if err != nil {
		fail(err)
	}
	comps, subject, err := buildInventory(repo)
	if err != nil {
		fail(err)
	}
	if *release {
		if err := writeRelease(comps, *binary, *stage, *version, *outDir); err != nil {
			fail(err)
		}
		return
	}
	files, err := rootDocuments(subject, comps)
	if err != nil {
		fail(err)
	}
	if *check {
		if err := checkFiles(repo, files); err != nil {
			fail(err)
		}
		fmt.Println("sbom check passed")
		return
	}
	if err := writeFiles(repo, files); err != nil {
		fail(err)
	}
	fmt.Println("wrote SBOM.md, LICENSE-3RD-PARTY.md, sbom.cdx.json, sbom.spdx.json")
}

func rootDocuments(subject Component, comps []Component) (map[string][]byte, error) {
	return sbom.RootDocuments(edgeletDoc(subject, comps))
}

func writeRelease(comps []Component, binary, stage, version, outDir string) error {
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
	osName, arch, err := artifactName(binary)
	if err != nil {
		return err
	}
	sum, err := hashFile(binary)
	if err != nil {
		return err
	}
	subject, selected, err := selectArtifact(comps, osName, arch, version, sum)
	if err != nil {
		return err
	}
	if osName == "linux" {
		if stage == "" {
			return fmt.Errorf("-stage is required for a Linux release SBOM")
		}
		selected, err = applyStage(selected, stage, version, arch)
		if err != nil {
			return err
		}
	}
	cdx, err := sbom.RenderCDX(edgeletDoc(subject, selected))
	if err != nil {
		return err
	}
	spdx, err := sbom.RenderSPDX(edgeletDoc(subject, selected))
	if err != nil {
		return err
	}
	if outDir == "" {
		outDir = filepath.Dir(binary)
	}
	base := filepath.Base(binary)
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
