package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cLibraryFile = `glibc libc6-dev-armhf-cross 2.41-11cross1 all arm debian 13
libgcc libgcc-14-dev-armhf-cross 14.2.0-19cross1 all arm debian 13
libcap libcap-dev 1:2.75-10+b1 armhf arm debian 13
libseccomp libseccomp-dev 2.6.0-2 armhf arm debian 13
libsystemd libsystemd-dev 257.9-1~deb13u1 armhf arm debian 13
json-c libjson-c-dev 0.18+ds-1 armhf arm debian 13
`

func TestApplyCLibraries(t *testing.T) {
	cases := []struct {
		name string
		body string
		arch string
		err  string
	}{
		{"complete", cLibraryFile, "arm", ""},
		{"other architecture", cLibraryFile, "riscv64", "not riscv64"},
		{"missing library", strings.Replace(cLibraryFile, "glibc ", "musl ", 1), "arm", "has no glibc"},
		{"short line", "glibc libc6-dev 2.41\n", "arm", "bad line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "c-libraries.txt")
			if err := os.WriteFile(file, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			comps, err := cLibraryComponents("..", Pins{Crun: "1.0"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := applyCLibraries(edgeletKube, comps, file, "v1", tc.arch)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			purls := map[string]string{}
			for _, c := range got {
				purls[c.Name] = c.PURL
			}
			for name, want := range map[string]string{
				"glibc":   "pkg:deb/debian/libc6-dev-armhf-cross@2.41-11cross1?arch=all&distro=debian-13",
				"libcap":  "pkg:deb/debian/libcap-dev@1%3A2.75-10%2Bb1?arch=armhf&distro=debian-13",
				"libcrun": "pkg:generic/libcrun?linked-into=crun",
			} {
				if purls[name] != want {
					t.Errorf("%s = %s, want %s", name, purls[name], want)
				}
			}
		})
	}
	if _, err := applyCLibraries(edgelet, nil, filepath.Join(t.TempDir(), "none"), "v1", "arm"); err == nil {
		t.Error("a build without the package list was accepted")
	}
}
