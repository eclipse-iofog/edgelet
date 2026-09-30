package admission

import (
	"testing"

	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

type capableEngine struct {
	engine.ContainerEngine
	specCompare *bool
	swept       string
}

func (c *capableEngine) SetContainerSpecCompare(allow bool) { *c.specCompare = allow }
func (c *capableEngine) SweepOrphanExecSessions(id string, _ map[string]struct{}) error {
	c.swept = id
	return nil
}

// The process manager asserts optional capabilities on the engine it holds;
// the admission wrapper must not hide them.
func TestWrapperForwardsOptionalCapabilities(t *testing.T) {
	allowed := false
	inner := &capableEngine{specCompare: &allowed}
	var held engine.ContainerEngine = &admissionEngine{ContainerEngine: inner}

	g, ok := held.(interface{ SetContainerSpecCompare(bool) })
	if !ok {
		t.Fatal("the wrapper hides SetContainerSpecCompare")
	}
	g.SetContainerSpecCompare(true)
	if !allowed {
		t.Fatal("SetContainerSpecCompare did not reach the wrapped engine")
	}

	s, ok := held.(engine.ExecOrphanSweeper)
	if !ok {
		t.Fatal("the wrapper hides ExecOrphanSweeper")
	}
	if err := s.SweepOrphanExecSessions("c1", nil); err != nil || inner.swept != "c1" {
		t.Fatalf("sweep did not reach the wrapped engine: err=%v swept=%q", err, inner.swept)
	}
}
