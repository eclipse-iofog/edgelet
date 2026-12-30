package control

import (
	"context"
	"sync"

	"k8s.io/client-go/rest"
)

// maxWarnings limits the memory of warningsOnce, because a warning can name an
// object.
const maxWarnings = 256

// warningsOnce logs each warning of the API server once. The components of this
// process ask for deprecated APIs again and again. The API server, for example,
// reads the Endpoints of its own Service every 10 seconds, and each line in the
// log costs disk writes on an idle node. The commands of kube-apiserver and
// kube-controller-manager turn all warnings off, but this server does not run
// them, and a warning about a manifest that it applies is worth one line.
type warningsOnce struct {
	rest.WarningLogger

	mu     sync.Mutex
	logged map[string]struct{}
}

// HandleWarningHeaderWithContext logs a text that it has not logged before.
// After maxWarnings texts it starts again with an empty list.
func (w *warningsOnce) HandleWarningHeaderWithContext(ctx context.Context, code int, agent, text string) {
	if code == 299 && w.first(text) {
		w.WarningLogger.HandleWarningHeaderWithContext(ctx, code, agent, text)
	}
}

func (w *warningsOnce) first(text string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, found := w.logged[text]; found {
		return false
	}
	if w.logged == nil || len(w.logged) >= maxWarnings {
		w.logged = make(map[string]struct{})
	}
	w.logged[text] = struct{}{}
	return true
}
