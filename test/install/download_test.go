//go:build linux

package install

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runWithRelease runs install.sh against a release that a stub of curl serves.
func (n node) runWithRelease(tag, sums string, args ...string) (string, error) {
	n.t.Helper()
	n.write("release/latest", `  "tag_name": "`+tag+`",`)
	n.write("release/binary", "downloaded")
	n.write("release/SHA256SUMS", sums)
	n.write("bin/curl", `#!/bin/sh
for arg in "$@"; do
	[ "$last" != -o ] || out=$arg
	last=$arg
done
case $last in
*/releases/latest) cat "`+n.dir+`/release/latest" ;;
*/SHA256SUMS) cp "`+n.dir+`/release/SHA256SUMS" "$out" ;;
*) cp "`+n.dir+`/release/binary" "$out" ;;
esac
`)
	if err := os.Chmod(filepath.Join(n.dir, "bin/curl"), 0o700); err != nil { // #nosec G302 -- a stub program must be executable
		n.t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{filepath.Join(n.dir, "install.sh"), "--arch=amd64"}, args...)...) // #nosec G204 -- fixed script and arguments
	cmd.Env = append(os.Environ(), "PATH="+n.dir+"/bin:"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDownloadIsChecked(t *testing.T) {
	good := fmt.Sprintf("%x  edgelet-linux-amd64\n", sha256.Sum256([]byte("downloaded")))
	bad := fmt.Sprintf("%x  edgelet-linux-amd64\n", sha256.Sum256([]byte("something else")))
	for _, tt := range []struct {
		name, tag, sums string
		args            []string
		wantErr         string
	}{
		{name: "latest release", tag: "v1.2.3", sums: good},
		{name: "wrong checksum", tag: "v1.2.3", sums: bad, wantErr: "SHA256 mismatch"},
		{name: "no checksum", tag: "v1.2.3", sums: "", wantErr: "has no checksum for edgelet-linux-amd64"},
		{name: "wrong checksum from the user", tag: "v1.2.3", sums: good, args: []string{"--expected-sha256=00"}, wantErr: "SHA256 mismatch"},
		{name: "no answer", sums: good, wantErr: "Could not look up the latest release"},
		{name: "release of another product", tag: "edgelet-kube-v1.0.0", sums: good, wantErr: "is not an Edgelet release"},
		{name: "release of another product, version given", tag: "edgelet-kube-v1.0.0", sums: good, args: []string{"--version=v1.2.3"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(t, "", "")
			out, err := n.runWithRelease(tt.tag, tt.sums, tt.args...)
			_, statErr := os.Stat(filepath.Join(n.dir, "usr/local/bin/edgelet"))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(out, tt.wantErr) {
					t.Errorf("err = %v, want %q in:\n%s", err, tt.wantErr, out)
				}
				if statErr == nil {
					t.Error("the binary was installed")
				}
				return
			}
			if err != nil || statErr != nil {
				t.Fatalf("install.sh: %v, binary: %v\n%s", err, statErr, out)
			}
			if got := n.read("usr/local/bin/edgelet"); got != "downloaded" {
				t.Errorf("installed %q", got)
			}
		})
	}
}

func TestLocalBinaryIsChecked(t *testing.T) {
	for name, content := range map[string]string{"right": "new", "wrong": "other"} {
		t.Run(name, func(t *testing.T) {
			n := newNode(t, "", "")
			n.write("SHA256SUMS", fmt.Sprintf("%x  new-binary\n", sha256.Sum256([]byte(content))))
			out, err := n.runWithRelease("", "", "--version=v2", "--airgap",
				"--bin-path="+filepath.Join(n.dir, "new-binary"), "--checksum-path="+filepath.Join(n.dir, "SHA256SUMS"))
			if (err == nil) != (name == "right") {
				t.Errorf("err = %v\n%s", err, out)
			}
		})
	}
}

// A rollback without a cached binary checks the download against the checksum
// of the binary that the node ran.
func TestRollbackDownloadIsChecked(t *testing.T) {
	for _, tt := range []struct{ name, recorded, sums, wantErr string }{
		{name: "recorded checksum", recorded: "downloaded"},
		{name: "another file", recorded: "something else", wantErr: "SHA256 mismatch"},
		{name: "nothing recorded", sums: "downloaded"},
		{name: "nothing recorded, wrong release checksum", sums: "something else", wantErr: "SHA256 mismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := newNode(t, config("edgelet", edgeletURL), "edgelet")
			previous := "previous_version=v1\nprevious_download_url=https://example.com/v1/edgelet-linux-amd64\n"
			if tt.recorded != "" {
				previous += fmt.Sprintf("previous_binary_sha256=%x\n", sha256.Sum256([]byte(tt.recorded)))
			}
			n.write("var/backups/edgelet/previous-release", previous)
			sums := ""
			if tt.sums != "" {
				sums = fmt.Sprintf("%x  edgelet-linux-amd64\n", sha256.Sum256([]byte(tt.sums)))
			}
			out, err := n.runWithRelease("", sums, "--rollback")
			want := "downloaded"
			if tt.wantErr != "" {
				want = "old"
				if err == nil || !strings.Contains(out, tt.wantErr) {
					t.Errorf("err = %v, want %q in:\n%s", err, tt.wantErr, out)
				}
			} else if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got := n.read("usr/local/bin/edgelet"); got != want {
				t.Errorf("installed %q, want %q", got, want)
			}
		})
	}
}
