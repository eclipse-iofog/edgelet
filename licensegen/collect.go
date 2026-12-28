package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Datasance/license-gen/gomod"
)

const mainModule = "github.com/eclipse-iofog/edgelet"

func edgeletInventory(repo string, _ []string) ([]Component, Component, error) {
	pins, err := parsePins(repo + "/scripts/version.sh")
	if err != nil {
		return nil, Component{}, err
	}
	mods, err := gomod.Collect(repo, []gomod.Set{{Required: runtimeClosures(), Tests: testClosures()}},
		gomod.Options{PropPrefix: propPrefix, Skip: []string{mainModule}})
	if err != nil {
		return nil, Component{}, err
	}
	gpl, err := readNotice(repo, "gpl-2.0.txt")
	if err != nil {
		return nil, Component{}, err
	}
	goLicense, err := readNotice(repo, "go-bsd.txt")
	if err != nil {
		return nil, Component{}, err
	}

	byRef := map[string]*Component{}
	var order []string
	add := func(c Component) {
		if prev, ok := byRef[c.Ref]; ok {
			prev.Closures = uniqueStrings(append(prev.Closures, c.Closures...))
			return
		}
		cp := c
		byRef[c.Ref] = &cp
		order = append(order, c.Ref)
	}

	var containerdPath, containerdVersion string
	for _, comp := range mods {
		add(comp)
		if strings.HasPrefix(comp.Ref, "pkg:golang/github.com/k3s-io/containerd/v2@") {
			containerdPath = comp.Name
			containerdVersion = comp.Version
		}
		if comp.Name == "modernc.org/sqlite" {
			dir, err := gomod.Dir(repo, comp.Name, comp.Version)
			if err != nil {
				return nil, Component{}, err
			}
			sqlite, err := sqliteComponent(gomod.Module{Path: comp.Name, Version: comp.Version, Dir: dir}, comp.Ref, comp.Scope, comp.Closures)
			if err != nil {
				return nil, Component{}, err
			}
			add(sqlite)
		}
	}
	if containerdVersion == "" {
		return nil, Component{}, fmt.Errorf("containerd module is not in the build list")
	}
	shimSource := shim{
		path:    containerdPath,
		version: containerdVersion,
		note:    "Separate ELF built from the same containerd module that is linked into the fat runtime. It is not a second copy of that module's version.",
	}
	for _, c := range embedComponents(pins, shimSource, "bin/busybox, bin/ip, and bin/aux", gpl) {
		add(c)
	}
	clibs, err := cLibraryComponents(repo, pins)
	if err != nil {
		return nil, Component{}, err
	}
	for _, c := range clibs {
		add(c)
	}
	add(pauseComponent(pins))
	add(goComponent(pins, goLicense))

	comps := make([]Component, 0, len(order))
	for _, ref := range order {
		comps = append(comps, *byRef[ref])
	}
	sortComponents(comps)
	subject := Component{
		Ref:     "pkg:golang/github.com/eclipse-iofog/edgelet",
		Type:    "application",
		Name:    "edgelet",
		Version: "NOASSERTION",
		PURL:    "pkg:golang/github.com/eclipse-iofog/edgelet",
		Scope:   scopeRequired,
		License: "NOASSERTION",
		Note:    "Source tree of Edgelet. This document does not describe one built binary. edgelet-kube has its own SBOM in kube/.",
	}
	return comps, subject, nil
}

func goComponent(pins Pins, text string) Component {
	return Component{
		Ref:         "pkg:generic/go@" + pins.Go,
		Type:        "library",
		Name:        "Go",
		Version:     pins.Go,
		PURL:        "pkg:generic/go@" + pins.Go,
		Scope:       scopeRequired,
		License:     "BSD-3-Clause",
		LicenseText: text,
		Relation:    relDepends,
		Note:        "Toolchain pin from scripts/version.sh. The SBOM does not record the patch level of the machine that generated it.",
	}
}

func sqliteComponent(mod gomod.Module, parent, parentScope string, closures []string) (Component, error) {
	ver, err := readSQLiteVersion(mod.Dir)
	if err != nil {
		return Component{}, fmt.Errorf("SQLITE_VERSION in %s: %w", mod.Path, err)
	}
	raw, err := os.ReadFile(filepath.Join(mod.Dir, "LICENSE-SQLITE"))
	if err != nil {
		return Component{}, fmt.Errorf("LICENSE-SQLITE: %w", err)
	}
	text := normalizeNewlines(string(raw))
	return Component{
		Ref:         "pkg:generic/sqlite@" + ver,
		Type:        "library",
		Name:        "SQLite",
		Version:     ver,
		PURL:        "pkg:generic/sqlite@" + ver,
		Scope:       parentScope,
		License:     "LicenseRef-SQLite-PublicDomain",
		LicenseText: text,
		Closures:    append([]string(nil), closures...),
		Relation:    relContains,
		ContainedBy: parent,
		Props:       []Prop{prop("edgelet:contained-by", parent)},
		Note:        "Linked inside modernc.org/sqlite. The version is the SQLITE_VERSION constant in that module, which go list does not report.",
	}, nil
}

func runtimeClosures() []gomod.Closure {
	return []gomod.Closure{
		{Name: "linux-thin", Env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./cmd/edgelet"}},
		{Name: "linux-fat", Env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, Pkgs: []string{"./cmd/edgelet-server"}},
		{Name: "darwin", Env: []string{"GOOS=darwin", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./cmd/edgelet"}},
		{Name: "windows", Env: []string{"GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./cmd/edgelet"}},
	}
}

func testClosures() []gomod.Closure {
	return []gomod.Closure{
		{Name: "test-linux", Env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./..."}, Test: true, AllowErrors: true},
		{Name: "test-linux-cgo", Env: []string{"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1"}, Pkgs: []string{"./cmd/edgelet-server", "./pkg/containerd/..."}, Test: true, AllowErrors: true},
		{Name: "test-darwin", Env: []string{"GOOS=darwin", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./..."}, Test: true, AllowErrors: true},
		{Name: "test-windows", Env: []string{"GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0"}, Pkgs: []string{"./..."}, Test: true, AllowErrors: true},
	}
}

func readNotice(repo, name string) (string, error) {
	raw, err := os.ReadFile(repo + "/licensegen/notice/" + name)
	if err != nil {
		return "", err
	}
	return normalizeNewlines(string(raw)), nil
}
