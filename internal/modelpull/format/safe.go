package format

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
	"github.com/klauspost/compress/gzip"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// BlobOpener opens a stored blob by digest (sha256:…).
type BlobOpener interface {
	Open(digest string) (io.ReadCloser, error)
}

// BlobLinker is a BlobOpener that can make a content file the same file as a blob.
type BlobLinker interface {
	// Link reports false when the content needs a copy of its own.
	Link(digest, dest string) (bool, error)
}

func safeJoin(root, rel string) (string, error) {
	raw := filepath.ToSlash(rel)
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("empty content path")
	}
	if strings.Contains(raw, "..") {
		return "", fmt.Errorf("content path %q escapes destination", rel)
	}
	cleaned := filepath.Clean("/" + raw)
	rel = strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." {
		return "", errors.New("empty content path")
	}
	dest := filepath.Join(root, filepath.FromSlash(rel))
	relToRoot, err := filepath.Rel(filepath.Clean(root), dest)
	if err != nil || strings.HasPrefix(relToRoot, "..") {
		return "", fmt.Errorf("content path %q escapes destination", rel)
	}
	return dest, nil
}

// maxTarEntryBytes caps a single tar member so a hostile archive cannot
// expand without bound while unpacking into content/.
const maxTarEntryBytes int64 = 512 << 30

func copyBlobToFile(opener BlobOpener, digest, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { // #nosec G301 -- materialized content dir must be traversable
		return fmt.Errorf("create content directory: %w", err)
	}
	rc, err := opener.Open(digest)
	if err != nil {
		return fmt.Errorf("open blob %s: %w", digest, err)
	}
	defer func() {
		_ = rc.Close()
	}()
	// Two layers can name the same path. The first one can share its data with the
	// blob store, so its name is removed, never written to.
	if err := removeFile(dest); err != nil {
		return err
	}
	// A clone shares the data until one side is written. Without clone support, the
	// store decides whether content/ can be the same file as the blob.
	from := io.Reader(rc)
	var summer hash.Hash
	if src, ok := rc.(*os.File); ok {
		if err := cloneFile(src.Name(), dest); err == nil {
			return nil
		}
		if linker, ok := opener.(BlobLinker); ok {
			if linked, err := linker.Link(digest, dest); err != nil || linked {
				return err
			}
		}
		if _, seekErr := src.Seek(0, io.SeekStart); seekErr != nil {
			return fmt.Errorf("rewind blob %s: %w", digest, seekErr)
		}
		// Through the mount of another model, the file can have changed since the check.
		if info, err := src.Stat(); err == nil {
			if _, links, ok := fsutil.Links(info); ok && links > 1 {
				summer = sha256.New()
				from = io.TeeReader(rc, summer)
			}
		}
	}
	f, err := os.Create(dest) // #nosec G304 -- dest is validated by safeJoin under the model content root
	if err != nil {
		return fmt.Errorf("create content file %q: %w", dest, err)
	}
	if _, err := io.Copy(f, from); err != nil {
		_ = f.Close()
		return fmt.Errorf("write content file %q: %w", dest, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close content file %q: %w", dest, err)
	}
	if summer != nil && !strings.EqualFold("sha256:"+hex.EncodeToString(summer.Sum(nil)), digest) {
		return fmt.Errorf("blob %s changed while it was copied; pull again", digest)
	}
	return nil
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replace content file %q: %w", path, err)
	}
	return nil
}

func extractTar(r io.Reader, destDir string, gzipped bool) ([]string, error) {
	src := r
	if gzipped {
		gr, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("gzip reader: %w", err)
		}
		defer func() {
			_ = gr.Close()
		}()
		src = gr
	}
	tr := tar.NewReader(src)
	var paths []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar: %w", err)
		}
		name := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		if name == "" || name == "." {
			continue
		}
		dest, err := safeJoin(destDir, name)
		if err != nil {
			return nil, err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o755); err != nil { // #nosec G301 -- unpacked model dirs must be traversable
				return nil, fmt.Errorf("create tar directory: %w", err)
			}
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxTarEntryBytes {
				return nil, fmt.Errorf("tar entry %q has invalid size %d", name, hdr.Size)
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { // #nosec G301 -- unpacked model dirs must be traversable
				return nil, fmt.Errorf("create tar parent: %w", err)
			}
			if err := removeFile(dest); err != nil {
				return nil, err
			}
			f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, hdr.FileInfo().Mode().Perm()) // #nosec G304 -- dest is validated by safeJoin
			if err != nil {
				return nil, fmt.Errorf("create tar file %q: %w", name, err)
			}
			n, err := io.CopyN(f, tr, hdr.Size)
			if err != nil && !errors.Is(err, io.EOF) {
				_ = f.Close()
				return nil, fmt.Errorf("write tar file %q: %w", name, err)
			}
			if n != hdr.Size {
				_ = f.Close()
				return nil, fmt.Errorf("tar entry %q: wrote %d bytes, expected %d", name, n, hdr.Size)
			}
			if err := f.Close(); err != nil {
				return nil, fmt.Errorf("close tar file %q: %w", name, err)
			}
			paths = append(paths, name)
		default:
			// skip links and specials
		}
	}
	return paths, nil
}

// IsTarLayer reports whether a layer is unpacked instead of stored as one file.
func IsTarLayer(layer ocispec.Descriptor) bool {
	return isTarMedia(layer.MediaType)
}

func isTarMedia(mediaType string) bool {
	mt := strings.ToLower(mediaType)
	return strings.Contains(mt, "tar")
}

func isGzipTarMedia(mediaType string) bool {
	mt := strings.ToLower(mediaType)
	return strings.Contains(mt, "tar") && (strings.Contains(mt, "gzip") || strings.Contains(mt, "+gzip") || strings.HasSuffix(mt, ".gz"))
}

func contentRel(path string) string {
	return filepath.ToSlash(filepath.Join("content", path))
}
