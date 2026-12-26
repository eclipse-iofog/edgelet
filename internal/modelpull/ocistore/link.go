package ocistore

import (
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/eclipse-iofog/edgelet/internal/utils/fsutil"
)

func (s *Store) noteChecked(digest string, info os.FileInfo) {
	s.checkedMu.Lock()
	defer s.checkedMu.Unlock()
	s.checked[digest] = info
}

func (s *Store) unchangedSinceCheck(digest string, now os.FileInfo) bool {
	s.checkedMu.Lock()
	defer s.checkedMu.Unlock()
	then, ok := s.checked[digest]
	return ok && os.SameFile(then, now) && then.Size() == now.Size() && then.ModTime().Equal(now.ModTime())
}

// ModelBlobs gives one pull access to the blobs of its model.
//
// A model can share the file of a blob instead of keeping a copy. A microservice with a
// writable mount can then change the blob. So two models never share one file, and the
// store checks a blob before it is used again.
type ModelBlobs struct {
	store  *Store
	model  string
	linked map[string]struct{}
}

// ForModel returns the blobs for one pull of modelName.
func (s *Store) ForModel(modelName string) *ModelBlobs {
	return &ModelBlobs{store: s, model: modelName, linked: map[string]struct{}{}}
}

// Open opens a complete blob for reading.
func (b *ModelBlobs) Open(digest string) (io.ReadCloser, error) {
	return b.store.Open(digest)
}

// CanShare reports whether the model can use the file of the blob itself. It can when
// the file has no second name, or when only this model uses the blob: the other names
// are then its previous content and the mounts of its microservices.
func (b *ModelBlobs) CanShare(digest string) bool {
	if _, used := b.linked[digest]; used {
		return false
	}
	path, err := b.store.blobPath(digest)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	_, links, ok := fsutil.Links(info)
	if !ok {
		return false
	}
	return links == 1 || !b.store.claimedByOther(b.model, digest)
}

// Link makes dest a second name of the blob. It reports false when the model needs a
// copy, or when the file system has no hard links.
func (b *ModelBlobs) Link(digest, dest string) (bool, error) {
	path, err := b.store.blobPath(digest)
	if err != nil {
		return false, err
	}
	// One pull at a time decides, so that two models cannot take the same file.
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	if !b.CanShare(digest) {
		return false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("stat blob: %w", err)
	}
	if !b.store.unchangedSinceCheck(digest, info) {
		return false, fmt.Errorf("blob %s changed during the pull; pull again", digest)
	}
	if err := os.Link(path, dest); err != nil {
		return false, nil //nolint:nilerr // the caller copies the file instead
	}
	b.linked[digest] = struct{}{}
	return true, nil
}

func (s *Store) claimedByOther(modelName, digest string) bool {
	refs, err := s.readRefs()
	if err != nil {
		return true
	}
	for name, rec := range refs.Models {
		if name != modelName && slices.Contains(rec.Blobs, digest) {
			return true
		}
	}
	return false
}
