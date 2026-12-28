package main

import (
	"fmt"
	"net/url"
	"strings"
)

const cLibraryNote = "crun and the `linux-fat` program are linked statically. crun contains glibc, libgcc, libcap, libseccomp, libsystemd, and json-c from the build host, and libcrun, libocispec, and BLAKE3 from its own source tree. The `linux-fat` program contains glibc and libgcc. The shim and the CNI multicall contain no C library."

const cLibrarySource = "glibc, libgcc, libcap, libseccomp, libsystemd, and json-c in crun and the `linux-fat` program come from the Debian or Ubuntu packages of the build host. The release SBOM names each package and its version, and the distribution publishes its source. glibc, libseccomp, libsystemd, and libcrun are LGPL. The source and the build scripts of this repository allow a rebuild with a changed version of them."

// cLibrary is a C library that is linked statically into crun.
type cLibrary struct {
	name    string
	license string
	// notices are the files in licensegen/notice that make up its license text.
	notices []string
	// host is set for the libraries of the build host. The others are part of
	// the crun source.
	host bool
	// server is set when the fat runtime contains the library too.
	server bool
}

var cLibraries = []cLibrary{
	{name: "glibc", license: "LGPL-2.1-or-later", notices: []string{"glibc.txt", "lgpl-2.1.txt"}, host: true, server: true},
	{name: "libgcc", license: "GPL-3.0-or-later WITH GCC-exception-3.1", notices: []string{"gcc-exception-3.1.txt", "gpl-3.0.txt"}, host: true, server: true},
	{name: "libcap", license: "BSD-3-Clause OR GPL-2.0-only", notices: []string{"libcap.txt"}, host: true},
	{name: "libseccomp", license: "LGPL-2.1-only", notices: []string{"lgpl-2.1.txt"}, host: true},
	{name: "libsystemd", license: "LGPL-2.1-or-later", notices: []string{"lgpl-2.1.txt"}, host: true},
	{name: "json-c", license: "MIT", notices: []string{"json-c.txt"}, host: true},
	{name: "libcrun", license: "LGPL-2.1-or-later", notices: []string{"lgpl-2.1.txt"}},
	{name: "libocispec", license: "LicenseRef-libocispec", notices: []string{"libocispec.txt"}},
	{name: "BLAKE3", license: "CC0-1.0 OR Apache-2.0", notices: []string{"blake3.txt"}},
}

// cLibraryComponents have no version: that of the build host is only known in
// a release build, see applyCLibraries.
func cLibraryComponents(repo string, pins Pins) ([]Component, error) {
	crun := "pkg:github/containers/crun@" + pins.Crun
	var out []Component
	for _, lib := range cLibraries {
		var texts []string
		for _, name := range lib.notices {
			text, err := readNotice(repo, name)
			if err != nil {
				return nil, err
			}
			texts = append(texts, text)
		}
		note := "Linked statically into crun. Part of the source of the crun tag."
		switch {
		case lib.server:
			note = "Linked statically into crun and into the `linux-fat` program. It comes from the build host."
		case lib.host:
			note = "Linked statically into crun. It comes from the build host."
		}
		ref := "pkg:generic/" + strings.ToLower(lib.name) + "?linked-into=crun"
		out = append(out, Component{
			Ref:         ref,
			Type:        "library",
			Name:        lib.name,
			PURL:        ref,
			Scope:       scopeRequired,
			License:     lib.license,
			LicenseText: strings.Join(texts, "\n"),
			Closures:    []string{"linux"},
			Relation:    relContains,
			ContainedBy: crun,
			Props:       []Prop{prop("edgelet:contained-by", crun)},
			Note:        note,
		})
	}
	return out, nil
}

// applyCLibraries sets the package and version of the libraries that came from
// the build host. file is the output of scripts/c-library-versions.
func applyCLibraries(p product, comps []Component, file, version, arch string) ([]Component, error) {
	lines, err := readLines(file)
	if err != nil {
		return nil, fmt.Errorf("C libraries of the build: %w", err)
	}
	packages := map[string][]string{}
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 7 {
			return nil, fmt.Errorf("%s: bad line %q", file, line)
		}
		if fields[4] != arch {
			return nil, fmt.Errorf("%s is from a build for %s, not %s", file, fields[4], arch)
		}
		packages[fields[0]] = fields
	}
	for _, lib := range cLibraries {
		if !lib.host {
			continue
		}
		pkg, ok := packages[lib.name]
		if !ok {
			return nil, fmt.Errorf("%s has no %s", file, lib.name)
		}
		found := false
		for i := range comps {
			if comps[i].Name != lib.name {
				continue
			}
			found = true
			// <library> <package> <version> <package arch> <arch> <distribution> <release>
			ref := fmt.Sprintf("pkg:deb/%s/%s@%s?arch=%s&distro=%s-%s", pkg[5], pkg[1], url.QueryEscape(pkg[2]), pkg[3], pkg[5], pkg[6])
			comps[i].Ref, comps[i].PURL = ref, ref
			comps[i].Version = pkg[2]
			if lib.server {
				comps[i].Props = append(comps[i].Props, prop("edgelet:contained-by", fatRef(p, version, arch)))
			}
		}
		if !found {
			return nil, fmt.Errorf("no component named %s", lib.name)
		}
	}
	sortComponents(comps)
	return comps, nil
}
