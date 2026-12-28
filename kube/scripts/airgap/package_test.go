package airgap

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPackageScriptWritesPinList(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64", "arm", "riscv64"} {
		t.Run(arch, func(t *testing.T) {
			packageScriptWritesPinList(t, arch)
		})
	}
}

func packageScriptWritesPinList(t *testing.T, arch string) {
	t.Helper()
	root := kubeRoot(t)
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "images.tar")
	wantImages := ImagesFor(arch)
	var raw bytes.Buffer
	if err := WriteTar(&raw, wantImages); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tarPath, raw.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "ctr.log")
	ctrPath := filepath.Join(dir, "ctr")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "$CTR_LOG"
if [ "$1" = "namespaces" ]; then
  exit 0
fi
case "$3 $4" in
"images pull" | "content fetch") exit 0 ;;
"images export")
  shift 4
  while [ "${1#--}" != "$1" ]; do shift; done
  cp "$CTR_TAR" "$1"
  exit 0
  ;;
esac
echo "unexpected: $*" >&2
exit 1
`
	if err := os.WriteFile(ctrPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "edgelet-kube-airgap-images-"+arch+".tar.zst")
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "package-airgap"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"ARCH="+arch,
		"OUT="+out,
		"CTR="+ctrPath,
		"CTR_LOG="+logPath,
		"CTR_TAR="+tarPath,
		"GOWORK=off",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("package-airgap: %v\n%s", err, output)
	}
	names, err := ListFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, wantImages) {
		t.Fatalf("archive %v", names)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	assertCtrExportsPinList(t, string(log), arch)
}

func TestPackageScriptRefusesOtherArch(t *testing.T) {
	root := kubeRoot(t)
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "package-airgap"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "ARCH=ppc64le", "GOWORK=off")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("unsupported architecture was built")
	}
	if !strings.Contains(string(output), "unsupported architecture") {
		t.Fatalf("output %s", output)
	}
}

func TestPackageScriptSkipsRuntimeEmbed(t *testing.T) {
	root := kubeRoot(t)
	out := filepath.Join(root, "cmd", "edgelet-kube", "embed", AssetAMD64)
	t.Cleanup(func() {
		_ = os.Remove(out)
	})
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "package-airgap"))
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "ARCH=amd64", "OUT="+out, "GOWORK=off")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("archive was written into the runtime")
	}
	if !strings.Contains(string(output), "beside the binary") {
		t.Fatalf("output %s", output)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestRuntimeBuildOmitsAirgapAsset(t *testing.T) {
	root := kubeRoot(t)
	for _, rel := range []string{
		"scripts/build.sh",
		"scripts/pack/main.go",
		"scripts/bundle-stage.sh",
		"cmd/edgelet-kube/embed.go",
		"cmd/edgelet-kube/extract.go",
		"internal/bundle/archive.go",
	} {
		body, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), AssetAMD64) {
			t.Fatalf("%s links the airgap archive", rel)
		}
	}
	matches, err := filepath.Glob(filepath.Join(root, "cmd", "edgelet-kube", "embed", "*airgap*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatal(matches)
	}
}

func assertCtrExportsPinList(t *testing.T, log, arch string) {
	t.Helper()
	get := "images pull"
	platforms := []string{"--platform=linux/" + arch}
	if arch == "arm" {
		// Traefik has an ARMv6 variant only, the other images have ARMv7.
		get = "content fetch"
		platforms = []string{"--platform=linux/arm/v7", "--platform=linux/arm/v6"}
	}
	var pulled []string
	var exported []string
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		args, found := strings.CutPrefix(line, "-n k8s.io ")
		if !found {
			continue
		}
		fields := strings.Fields(args)
		command, rest := strings.Join(fields[:2], " "), fields[2:]
		if len(rest) <= len(platforms) || !slices.Equal(rest[:len(platforms)], platforms) {
			t.Fatalf("platforms of %s", line)
		}
		rest = rest[len(platforms):]
		switch command {
		case get:
			if command == "images pull" && !slices.Contains(rest, "--local") {
				t.Fatalf("pull can skip a shared layer: %s", line)
			}
			pulled = append(pulled, rest[len(rest)-1])
		case "images export":
			exported = rest[1:]
		default:
			t.Fatalf("unexpected: %s", line)
		}
	}
	want := ImagesFor(arch)
	if !slices.Equal(pulled, want) {
		t.Fatalf("pulled %v", pulled)
	}
	if !slices.Equal(exported, want) {
		t.Fatalf("exported %v", exported)
	}
}

func kubeRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}
