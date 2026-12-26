// Package main writes the zstd bundle the thin binary embeds.
// The bundle contains the fat runtime and the aux binaries. It contains no OCI image.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/eclipse-iofog/edgelet-kube/internal/bundle"
)

func main() {
	stage := flag.String("stage", "", "directory whose bin tree is packed")
	out := flag.String("out", "", "directory for the zstd bundle")
	flag.Parse()
	if err := pack(*stage, *out); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "pack: %v\n", err)
		os.Exit(1)
	}
}

func pack(stage, out string) error {
	if stage == "" || out == "" {
		return errors.New("stage and out are required")
	}
	tarball, err := bundle.Pack(stage)
	if err != nil {
		return err
	}
	packed, err := compress(tarball)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(packed)
	name := hex.EncodeToString(sum[:]) + ".tar.zst"
	if err := os.MkdirAll(out, 0o755); err != nil {
		return fmt.Errorf("mkdir bundle dir: %w", err)
	}
	old, err := filepath.Glob(filepath.Join(out, "*.tar.zst"))
	if err != nil {
		return fmt.Errorf("list bundles: %w", err)
	}
	for _, path := range old {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove %s: %w", path, err)
		}
	}
	dest := filepath.Join(out, name)
	if err := os.WriteFile(dest, packed, 0o644); err != nil {
		return fmt.Errorf("write bundle: %w", err)
	}
	fmt.Println(dest)
	return nil
}

// compress runs the zstd command with the options of the agent bundle
// (scripts/package-data). The Go zstd library has no level above its best one,
// which makes a larger bundle. The 32 MiB window fits the limit of pkg/untar.
func compress(tarball []byte) ([]byte, error) {
	var out bytes.Buffer
	cmd := exec.Command("zstd", "-q", "-T0", "-19", "--long=25", "-c")
	cmd.Stdin = bytes.NewReader(tarball)
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("zstd: %w", err)
	}
	return out.Bytes(), nil
}
