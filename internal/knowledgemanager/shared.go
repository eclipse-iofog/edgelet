package knowledgemanager

import (
	"strings"
	"sync"

	"github.com/eclipse-iofog/edgelet/internal/store"
)

type sharedKey struct {
	db   *store.DB
	root string
}

var (
	sharedMu       sync.Mutex
	sharedManagers = map[sharedKey]*Manager{}
)

// Shared returns the one Manager for db and knowledgeRoot. A pull is known only to the
// Manager that started it. The Controller sync, the API and prune use the same
// Manager, so that prune leaves a running pull alone, one name is not pulled twice
// at the same time, and the pull limit holds for the node.
func Shared(db *store.DB, knowledgeRoot string) *Manager {
	key := sharedKey{db: db, root: strings.TrimSpace(knowledgeRoot)}
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if m, ok := sharedManagers[key]; ok {
		return m
	}
	m := New(db, knowledgeRoot)
	sharedManagers[key] = m
	return m
}
