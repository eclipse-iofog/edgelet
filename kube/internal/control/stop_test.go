package control

import (
	"context"
	"slices"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/config"
)

func TestShutdownDoesNotWaitForWatches(t *testing.T) {
	srv := config.Defaults()
	if args := apiServerArgs(srv, "unix:///kine.sock", "", "", certPaths{}); !containsArg(args, "--shutdown-send-retry-after=true") {
		t.Fatalf("args %v", args)
	}
	srv.KubeAPIServerArg = []string{"shutdown-send-retry-after=false"}
	if args := apiServerArgs(srv, "unix:///kine.sock", "", "", certPaths{}); !containsArg(args, "--shutdown-send-retry-after=false") {
		t.Fatalf("args %v", args)
	}
}

func TestActiveNamesWhatIsStillRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rt := &Runtime{cancel: cancel}
	hold := make(chan struct{})
	rt.launch(ctx, "slow", make(chan error, 1), func(context.Context) error { <-hold; return nil })
	rt.launch(ctx, "clean", make(chan error, 1), func(ctx context.Context) error { <-ctx.Done(); return nil })
	if got := rt.active(); !slices.Equal(got, []string{"clean", "slow"}) {
		t.Fatalf("active %v", got)
	}
	close(hold)
	rt.Stop()
	if got := rt.active(); len(got) != 0 {
		t.Fatalf("active %v", got)
	}
}
