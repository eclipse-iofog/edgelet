package fieldagent

import (
	"encoding/json"
	"testing"

	"github.com/eclipse-iofog/edgelet/internal/observedgen"
)

type genStore map[string]int64

func (g genStore) LoadObservedGenerations() (map[string]int64, error) {
	out := map[string]int64{}
	for k, v := range g {
		out[k] = v
	}
	return out, nil
}
func (g genStore) SaveObservedGeneration(uuid string, generation int64) error {
	g[uuid] = generation
	return nil
}

func TestAnnotateObservedGeneration(t *testing.T) {
	raw := `[{"id":"a","status":"RUNNING"},{"id":"b","status":"QUEUED"}]`
	out := annotateMicroserviceStatusObservedGeneration(raw, map[string]int64{"a": 7})
	var items []map[string]any
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatal(err)
	}
	if items[0]["observedGeneration"] != float64(7) {
		t.Fatalf("a: %v", items[0])
	}
	if _, ok := items[1]["observedGeneration"]; ok {
		t.Fatalf("b was never observed: %v", items[1])
	}
	if got := annotateMicroserviceStatusObservedGeneration(raw, nil); got != raw {
		t.Fatalf("nothing observed changed the JSON: %s", got)
	}
}

func TestParseGenerationAndRebuildByGeneration(t *testing.T) {
	observedgen.SetStore(genStore{"seen": 4})
	defer observedgen.SetStore(nil)
	parse := func(uuid string, gen, rebuildGen float64, rebuild bool) bool {
		ms, err := parseMicroservice(map[string]any{"uuid": uuid, "imageId": "img", "generation": gen,
			"rebuildGeneration": rebuildGen, "rebuild": rebuild})
		if err != nil {
			t.Fatal(err)
		}
		if ms.Generation != int64(gen) || ms.RebuildGeneration != int64(rebuildGen) {
			t.Fatalf("%s: generation %d/%d", uuid, ms.Generation, ms.RebuildGeneration)
		}
		return ms.Rebuild
	}
	if !parse("seen", 6, 5, false) {
		t.Fatal("a rebuild above the observed generation was not done: its response was lost")
	}
	if parse("seen", 6, 4, false) {
		t.Fatal("a rebuild already converged past was done again")
	}
	if parse("never", 6, 5, false) {
		t.Fatal("a microservice never run here is created, not rebuilt")
	}
	if !parse("never", 6, 0, true) {
		t.Fatal("the rebuild flag still works")
	}
}
