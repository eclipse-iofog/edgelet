package images

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"github.com/eclipse-iofog/edgelet-kube/scripts/airgap"
	"github.com/fsnotify/fsnotify"
)

// Config selects the images directory and the containerd socket.
type Config struct {
	// Dir is the images directory. An empty value uses paths.ImagesDir.
	Dir string
	// Socket is the containerd gRPC socket.
	Socket string
	// Pull replaces the registry fetch. A nil Pull uses the CRI image service.
	Pull func(ctx context.Context, ref string) error
	// Images are the references an empty directory pulls. Nil uses the pinned
	// list for this architecture.
	Images []string
	// Registry is the prefix applied to pin-list images. Empty leaves those names unchanged.
	Registry string
	// Settle is how long a new archive must stay unchanged before import.
	// An empty value waits one second.
	Settle time.Duration
	// Log receives watch errors. A nil Log uses standard error.
	Log io.Writer
}

type runner struct {
	dir      string
	store    Store
	settle   time.Duration
	log      io.Writer
	images   []string
	registry string

	mu       sync.Mutex
	imported imports

	downloads sync.WaitGroup
}

// Run imports archives from the images directory into containerd and pins them.
// An archive that did not change since its last import is not read again.
// For an empty directory, Run pins the listed images that are already in
// containerd and downloads the others after it returns. A failed download is
// logged, and kubelet pulls that image when a pod needs it.
// The directory stays watched until ctx is canceled, so a tar added later is
// imported without a process restart. Kubelet is not started.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Dir == "" {
		cfg.Dir = paths.ImagesDir
	}
	if cfg.Settle <= 0 {
		cfg.Settle = time.Second
	}
	if cfg.Log == nil {
		cfg.Log = os.Stderr
	}
	store, err := openStore(cfg.Socket)
	if err != nil {
		return err
	}
	if cfg.Pull != nil {
		store = &pullFunc{Store: store, pull: cfg.Pull}
	}
	if cfg.Images == nil {
		cfg.Images = airgap.ImagesFor(runtime.GOARCH)
	}
	_, err = run(ctx, cfg, store)
	return err
}

type pullFunc struct {
	Store
	pull func(context.Context, string) error
}

func (p *pullFunc) Pull(ctx context.Context, ref string) error {
	return p.pull(ctx, ref)
}

func run(ctx context.Context, cfg Config, store Store) (*runner, error) {
	dir := cfg.Dir
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- image import directory is operator-visible
		_ = store.Close()
		return nil, fmt.Errorf("create images directory: %w", err)
	}
	r := &runner{
		dir:      dir,
		store:    store,
		settle:   cfg.Settle,
		log:      cfg.Log,
		images:   cfg.Images,
		registry: cfg.Registry,
		imported: readImports(dir),
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("watch images directory: %w", err)
	}
	if err := watcher.Add(dir); err != nil {
		_ = watcher.Close()
		_ = store.Close()
		return nil, fmt.Errorf("watch images directory: %w", err)
	}
	done := make(chan struct{})
	missing, err := r.scan(ctx)
	if err == nil && len(missing) > 0 {
		r.downloads.Add(1)
		go func() {
			defer r.downloads.Done()
			r.download(ctx, missing)
		}()
	}
	go func() {
		r.loop(ctx, watcher)
		close(done)
	}()
	if err != nil {
		_ = watcher.Close()
		<-done
		return nil, err
	}
	go func() {
		<-ctx.Done()
		_ = watcher.Close()
	}()
	return r, nil
}

// scan imports the archives. For an empty directory it pins the listed images
// containerd already has and returns the ones to download.
func (r *runner) scan(ctx context.Context) ([]string, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, fmt.Errorf("read images directory: %w", err)
	}
	var archives []string
	visible := 0
	for _, entry := range entries {
		name := entry.Name()
		if name == "" || strings.HasPrefix(name, ".") {
			continue
		}
		visible++
		path := filepath.Join(r.dir, name)
		if entry.IsDir() || !isArchive(name) {
			continue
		}
		archives = append(archives, path)
	}
	if visible == 0 {
		return r.pinPresent(ctx)
	}
	for _, path := range archives {
		if err := r.importFile(ctx, path); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (r *runner) pinPresent(ctx context.Context) ([]string, error) {
	var missing []string
	for _, ref := range r.images {
		have, err := r.store.Lookup(ctx, ref)
		if err != nil {
			return nil, err
		}
		// The tag can still name the image an earlier release pinned.
		if _, want, ok := strings.Cut(ref, "@"); have == "" || ok && have != want {
			missing = append(missing, ref)
			continue
		}
		if err := r.pin(ctx, []string{ref}); err != nil {
			return nil, err
		}
	}
	return missing, nil
}

func (r *runner) download(ctx context.Context, refs []string) {
	for _, ref := range refs {
		err := r.store.Pull(ctx, ref)
		if err == nil {
			err = r.pin(ctx, []string{ref})
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			_, _ = fmt.Fprintf(r.log, "edgelet-kube: image is not ready, continuing: %v\n", err)
		}
	}
}

func (r *runner) pin(ctx context.Context, names []string) error {
	// tag copies from the names keep records.
	if err := r.keep(ctx, names); err != nil {
		return err
	}
	tagged, err := r.tag(ctx, names)
	if err != nil {
		return err
	}
	if err := r.keep(ctx, tagged[len(names):]); err != nil {
		return err
	}
	return r.store.Pin(ctx, tagged)
}

func (r *runner) keep(ctx context.Context, names []string) error {
	for _, name := range names {
		if err := r.store.Keep(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) importFile(ctx context.Context, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.IsDir() || !isArchive(path) {
		return nil
	}
	r.mu.Lock()
	prev, ok := r.imported[filepath.Base(path)]
	r.mu.Unlock()
	if ok && prev.unchanged(info) {
		present, err := r.present(ctx, prev)
		if err != nil {
			return err
		}
		if present {
			// The registry prefix can differ from the one used at import.
			return r.pin(ctx, slices.Sorted(maps.Keys(prev.Images)))
		}
	}
	names, err := r.store.Import(ctx, path)
	if err != nil {
		return err
	}
	if err := r.pin(ctx, names); err != nil {
		return err
	}
	record := archiveRecord{Size: info.Size(), Modified: info.ModTime().UnixNano(), Images: map[string]string{}}
	for _, name := range names {
		digest, err := r.store.Lookup(ctx, name)
		if err != nil {
			return err
		}
		if digest == "" {
			_, _ = fmt.Fprintf(r.log, "edgelet-kube: %s does not contain %s for this platform\n", filepath.Base(path), name)
		}
		record.Images[name] = digest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.imported[filepath.Base(path)] = record
	// Without the record the next start imports the archive again.
	if err := r.imported.write(r.dir); err != nil {
		_, _ = fmt.Fprintf(r.log, "edgelet-kube: record image import: %v\n", err)
	}
	return nil
}

// present reports whether containerd still has every image of an archive.
func (r *runner) present(ctx context.Context, record archiveRecord) (bool, error) {
	if len(record.Images) == 0 {
		return false, nil
	}
	for name, want := range record.Images {
		have, err := r.store.Lookup(ctx, name)
		if err != nil {
			return false, err
		}
		if have == "" || have != want {
			return false, nil
		}
	}
	return true, nil
}

func (r *runner) tag(ctx context.Context, names []string) ([]string, error) {
	out := slices.Clone(names)
	for _, name := range names {
		for _, alias := range airgap.PrefixedNames(r.registry, name) {
			if slices.Contains(out, alias) {
				continue
			}
			if err := r.store.Retag(ctx, name, alias); err != nil {
				return nil, err
			}
			out = append(out, alias)
		}
	}
	return out, nil
}

func (r *runner) loop(ctx context.Context, watcher *fsnotify.Watcher) {
	defer func() {
		_ = watcher.Close()
		r.downloads.Wait()
		_ = r.store.Close()
	}()
	var timer *time.Timer
	var timerC <-chan time.Time
	pending := map[string]struct{}{}
	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			_, _ = fmt.Fprintf(r.log, "edgelet-kube: watch images: %v\n", err)
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}
			if !event.Has(fsnotify.Create) && !event.Has(fsnotify.Write) && !event.Has(fsnotify.Rename) {
				continue
			}
			if !isArchive(event.Name) {
				continue
			}
			pending[event.Name] = struct{}{}
			if timer == nil {
				timer = time.NewTimer(r.settle)
				timerC = timer.C
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(r.settle)
			}
		case <-timerC:
			timer = nil
			timerC = nil
			for path := range pending {
				delete(pending, path)
				if err := r.importFile(ctx, path); err != nil && ctx.Err() == nil {
					_, _ = fmt.Fprintf(r.log, "edgelet-kube: import %s: %v\n", path, err)
				}
			}
		}
	}
}
