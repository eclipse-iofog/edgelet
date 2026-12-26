package backup

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	// format is the layout of the file. A program refuses a higher one.
	format = 1

	manifestName   = "backup.json"
	databaseName   = "db/state.db"
	configName     = "config/config.yaml"
	configDropIns  = "config/config.yaml.d"
	registriesName = "config/registries.yaml"
	tlsName        = "server/tls"
	credName       = "server/cred"

	// maxManifest limits what is read before the checksums are known.
	maxManifest = 1 << 20
)

// errDamaged reports a file that is not a whole backup.
var errDamaged = errors.New("the file is damaged or is not a backup of edgelet-kube")

// Manifest is the first member of a backup. It lists all others.
type Manifest struct {
	Format     int       `json:"format"`
	Created    time.Time `json:"created"`
	Kubernetes string    `json:"kubernetes"`
	Node       string    `json:"node"`
	Files      []File    `json:"files"`
}

// File is one member of a backup.
type File struct {
	Name   string      `json:"name"`
	Mode   os.FileMode `json:"mode"`
	Size   int64       `json:"size"`
	SHA256 string      `json:"sha256"`
}

func (m Manifest) has(name string) bool {
	for _, file := range m.Files {
		if file.Name == name || strings.HasPrefix(file.Name, name+"/") {
			return true
		}
	}
	return false
}

// member is a file to write and where its content comes from.
type member struct {
	File
	open func() (io.ReadCloser, error)
}

// fromMemory keeps small files whole, so that a file that changes meanwhile
// still matches its checksum.
func fromMemory(name string, mode os.FileMode, body []byte) member {
	sum := sha256.Sum256(body)
	return member{
		File: File{Name: name, Mode: mode, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])},
		open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
	}
}

func fromFile(name, from string) (member, error) {
	open := func() (io.ReadCloser, error) { return os.Open(from) } // #nosec G304 -- the snapshot this program wrote
	file, err := open()
	if err != nil {
		return member{}, err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	if err != nil {
		return member{}, fmt.Errorf("read %s: %w", from, err)
	}
	return member{File: File{Name: name, Mode: 0o600, Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))}, open: open}, nil
}

func writeArchive(to io.Writer, manifest Manifest, members []member) error {
	for _, item := range members {
		manifest.Files = append(manifest.Files, item.File)
	}
	body, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	packed, err := zstd.NewWriter(to)
	if err != nil {
		return err
	}
	defer func() { _ = packed.Close() }()
	out := tar.NewWriter(packed)
	for _, item := range append([]member{fromMemory(manifestName, 0o600, body)}, members...) {
		if err := writeMember(out, item, manifest.Created); err != nil {
			return fmt.Errorf("write %s: %w", item.Name, err)
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	return packed.Close()
}

func writeMember(out *tar.Writer, item member, created time.Time) error {
	from, err := item.open()
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	header := &tar.Header{Typeflag: tar.TypeReg, Name: item.Name, Mode: int64(item.Mode.Perm()), Size: item.Size, ModTime: created}
	if err := out.WriteHeader(header); err != nil {
		return err
	}
	_, err = io.Copy(out, from)
	return err
}

// readArchive checks a backup and gives each member to use. A checksum is
// known to be right only after use has read the member to its end, so nothing
// may rely on a member before readArchive returns without an error.
func readArchive(from io.Reader, use func(File, io.Reader) error) (Manifest, error) {
	unpacked, err := zstd.NewReader(from)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", errDamaged, err)
	}
	defer unpacked.Close()
	in := tar.NewReader(unpacked)
	manifest, err := readManifest(in)
	if err != nil {
		return Manifest{}, err
	}
	for _, want := range manifest.Files {
		header, err := in.Next()
		if err != nil {
			return Manifest{}, fmt.Errorf("%w: %w", errDamaged, err)
		}
		if header.Name != want.Name || header.Size != want.Size || header.Typeflag != tar.TypeReg {
			return Manifest{}, fmt.Errorf("%w: %s is not as listed", errDamaged, want.Name)
		}
		hash := sha256.New()
		body := io.TeeReader(in, hash)
		if err := use(want, body); err != nil {
			return Manifest{}, err
		}
		if _, err := io.Copy(io.Discard, body); err != nil {
			return Manifest{}, fmt.Errorf("%w: %s: %w", errDamaged, want.Name, err)
		}
		if hex.EncodeToString(hash.Sum(nil)) != want.SHA256 {
			return Manifest{}, fmt.Errorf("%w: the checksum of %s is wrong", errDamaged, want.Name)
		}
	}
	if _, err := in.Next(); !errors.Is(err, io.EOF) {
		return Manifest{}, fmt.Errorf("%w: it has files that are not listed", errDamaged)
	}
	return manifest, nil
}

func readManifest(in *tar.Reader) (Manifest, error) {
	header, err := in.Next()
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", errDamaged, err)
	}
	if header.Name != manifestName || header.Size > maxManifest {
		return Manifest{}, fmt.Errorf("%w: it does not start with %s", errDamaged, manifestName)
	}
	var manifest Manifest
	if err := json.NewDecoder(in).Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: %w", errDamaged, err)
	}
	if manifest.Format > format {
		return Manifest{}, fmt.Errorf("a newer edgelet-kube made this backup (format %d, this program reads %d)", manifest.Format, format)
	}
	if manifest.Format < 1 {
		return Manifest{}, errDamaged
	}
	for _, file := range manifest.Files {
		if !known(file.Name) {
			return Manifest{}, fmt.Errorf("%w: unexpected file %q", errDamaged, file.Name)
		}
	}
	return manifest, nil
}

// known reports whether a restore has a place for this name.
func known(name string) bool {
	switch name {
	case databaseName, configName, registriesName:
		return true
	}
	dir, base := path.Split(name)
	if base == "" || base == "." || base == ".." || path.Clean(name) != name {
		return false
	}
	switch strings.TrimSuffix(dir, "/") {
	case configDropIns, tlsName, credName:
		return true
	}
	return false
}
