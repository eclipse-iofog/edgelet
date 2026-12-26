package runtimeapi

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/internal/workloadmeta"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

// selectorTestEngine knows a list of containers.
type selectorTestEngine struct {
	engine.ContainerEngine
	containers []engine.Container
	err        error
}

func (e *selectorTestEngine) GetAllContainers() ([]engine.Container, error) {
	return e.containers, e.err
}

func selectorContainer(id, uuid string) engine.Container {
	c := engine.Container{ID: id}
	if uuid != "" {
		c.Labels = map[string]string{workloadmeta.LabelMicroserviceUID: uuid}
	}
	return c
}

// newSelectorFacade has three microservices of the Controller, two local ones and
// their containers.
func newSelectorFacade(t *testing.T) (*Facade, *selectorTestEngine) {
	t.Helper()
	f := NewFacade()
	if err := f.db.Open(t.TempDir()); err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = f.db.Close() })

	t.Cleanup(f.fa.SetLatestMicroservicesForTest([]*models.Microservice{
		{MicroserviceUUID: "m-shop-web", ApplicationName: "shop", MicroserviceName: "web"},
		{MicroserviceUUID: "m-blog-web", ApplicationName: "blog", MicroserviceName: "web"},
		{MicroserviceUUID: "m-shop-cafe", ApplicationName: "shop", MicroserviceName: "cafe"},
	}))

	for uuid, name := range map[string]string{"l-db": "db", "l-cache": "cache"} {
		if err := f.db.UpsertLocalWorkload(&models.LocalDeployedMicroservice{
			LocalUUID: uuid, ApplicationName: "edgelet", MicroserviceName: name,
			ManifestYAML: "kind: Microservice", DesiredState: "running", RuntimeState: "running",
		}); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}

	eng := &selectorTestEngine{containers: []engine.Container{
		selectorContainer("1a2b", "m-shop-web"),
		selectorContainer("1a3c", "m-blog-web"),
		selectorContainer("9f00", "l-cache"),
		selectorContainer("7700", "left-over"),
		selectorContainer("e5e5", ""),
		{ID: "4400", Names: []string{"/postgres"}},
		{ID: "5500", Names: []string{"/edgelet_without-label"}},
	}}
	processmanager.ConfigureEngineForTest(eng)
	t.Cleanup(processmanager.ResetProcessManagerEngineForTest)
	return f, eng
}

func TestResolveMicroserviceID(t *testing.T) {
	tests := []struct {
		name       string
		selector   string
		containers []engine.Container // more containers
		want       string
		ambiguous  []string
		notFound   bool
		errText    string
	}{
		{name: "UUID", selector: "m-shop-web", want: "m-shop-web"},
		{name: "local UUID", selector: "l-db", want: "l-db"},
		{name: "name of a local microservice", selector: "db", want: "l-db"},
		{name: "name in another case", selector: "Cache", want: "l-cache"},
		{name: "application and name", selector: "shop.web", want: "m-shop-web"},
		{name: "local application and name", selector: "edgelet.db", want: "l-db"},
		{name: "name in two applications", selector: "web", ambiguous: []string{"m-blog-web", "m-shop-web"}},
		{name: "part of a name", selector: "we", notFound: true},
		{name: "unknown name", selector: "nothing", notFound: true},
		{name: "unknown application", selector: "other.web", notFound: true},
		{name: "unknown UUID", selector: "11111111-2222-3333-4444-555555555555", notFound: true},
		{name: "start of a container ID", selector: "9f", want: "l-cache"},
		{name: "start of two container IDs", selector: "1a", ambiguous: []string{"1a2b", "1a3c"}},
		{name: "container of somebody else", selector: "e5", errText: "not mapped"},
		{name: "UUID that only a container has", selector: "left-over", want: "left-over"},
		{name: "name of a container of somebody else", selector: "postgres", notFound: true},
		{name: "ID of a named container of somebody else", selector: "4400", errText: "not mapped"},
		{name: "container without a label", selector: "without-label", want: "without-label"},
		{name: "ID of a container without a label", selector: "55", want: "without-label"},
		{name: "name that is also the start of a container ID", selector: "db", containers: []engine.Container{selectorContainer("dbaa", "m-shop-web")}, ambiguous: []string{"l-db", "m-shop-web"}},
		{name: "name and container ID of the same microservice", selector: "db", containers: []engine.Container{selectorContainer("dbaa", "l-db")}, want: "l-db"},
		{name: "name that is the start of a container of somebody else", selector: "cafe", containers: []engine.Container{selectorContainer("cafe11", "")}, want: "m-shop-cafe"},
		{name: "name that is the start of two container IDs", selector: "db", containers: []engine.Container{selectorContainer("dbaa", ""), selectorContainer("dbbb", "m-blog-web")}, ambiguous: []string{"l-db", "m-blog-web"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, eng := newSelectorFacade(t)
			eng.containers = append(eng.containers, tt.containers...)

			got, err := f.ResolveMicroserviceID(tt.selector)
			var ambiguous *ErrAmbiguousMicroserviceSelector
			switch {
			case tt.ambiguous != nil:
				if !errors.As(err, &ambiguous) || !slices.Equal(ambiguous.Matches, tt.ambiguous) {
					t.Fatalf("got %q, %v; want ambiguous %v", got, err, tt.ambiguous)
				}
			case tt.notFound:
				if !IsMicroserviceNotFound(err) {
					t.Fatalf("got %q, %v; want not found", got, err)
				}
			case tt.errText != "":
				if err == nil || !strings.Contains(err.Error(), tt.errText) {
					t.Fatalf("got %q, %v; want %q", got, err, tt.errText)
				}
			case err != nil || got != tt.want:
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// When the engine does not answer, a name that can also be the start of a container ID
// is not certain.
func TestResolveMicroserviceID_EngineError(t *testing.T) {
	f, eng := newSelectorFacade(t)
	eng.err = errors.New("engine is down")
	if got, err := f.ResolveMicroserviceID("db"); err == nil {
		t.Fatalf("got %q, want the error of the engine", got)
	}
	if got, err := f.ResolveMicroserviceID("shop.web"); err != nil || got != "m-shop-web" {
		t.Fatalf("got %q, %v; this selector needs no engine", got, err)
	}
}

func TestRemoveRuntimeMicroservice_ByName(t *testing.T) {
	f, eng := newSelectorFacade(t)
	eng.containers = append(eng.containers,
		selectorContainer("cacade0123456789", "m-shop-web"), selectorContainer("dbaa0123456789", "l-cache"))
	var removed []string
	stubRemoveLocalMicroservice(t, func(uuid, _ string) error {
		removed = append(removed, uuid)
		return nil
	})

	for _, selector := range []string{"web", "nothing", "edgelet.nothing", "edgelet", "ca", "dbaa"} {
		if got, err := f.RemoveRuntimeMicroservice(selector); err == nil {
			t.Fatalf("rm %s = %q, want an error", selector, got)
		}
	}
	if len(removed) != 0 {
		t.Fatalf("removed %v", removed)
	}

	if got, err := f.RemoveRuntimeMicroservice("cache"); err != nil || got != "l-cache" {
		t.Fatalf("rm cache = %q, %v", got, err)
	}
	if !slices.Equal(removed, []string{"l-cache"}) {
		t.Fatalf("removed %v", removed)
	}
	if _, err := f.db.GetLocalWorkload("l-db"); err != nil {
		t.Fatalf("the other microservice is gone: %v", err)
	}
	// The name also starts the container ID of another microservice.
	if got, err := f.RemoveRuntimeMicroservice("db"); err != nil || got != "l-db" {
		t.Fatalf("rm db = %q, %v", got, err)
	}
	if _, err := f.RemoveRuntimeMicroservice("db"); !IsMicroserviceNotFound(err) {
		t.Fatalf("second rm db = %v, want not found", err)
	}
	if _, err := f.RemoveRuntimeMicroservice("cache"); !IsMicroserviceNotFound(err) {
		t.Fatalf("second rm = %v, want not found", err)
	}
}
