package control

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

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
	rt := &Runtime{cancel: cancel, stopAPI: func() {}}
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

func TestAPIServerStopsLast(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	apiCtx, stopAPI := context.WithCancel(t.Context())
	defer stopAPI()
	rt := &Runtime{cancel: cancel, stopAPI: stopAPI}
	errs := make(chan error, 2)
	rt.launchIn(apiCtx, &rt.api, "api", errs, func(ctx context.Context) error { <-ctx.Done(); return nil })
	apiRan := false
	rt.launch(ctx, "client", errs, func(ctx context.Context) error {
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		apiRan = apiCtx.Err() == nil
		return nil
	})
	rt.Stop()
	if !apiRan {
		t.Fatal("the API server was stopped before its client")
	}
	if got := rt.active(); len(got) != 0 {
		t.Fatalf("active %v", got)
	}
}

// kube-controller-manager ends the process when the API server is gone while
// it still creates its controllers. The API server therefore stops last.
func TestStopWhileControllersStart(t *testing.T) {
	// The API processes can be started once in a process.
	if os.Getenv("EDGELET_KUBE_EARLY_STOP") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStopWhileControllersStart$", "-test.count=1", "-test.timeout=4m")
		cmd.Env = append(os.Environ(), "EDGELET_KUBE_EARLY_STOP=1")
		out, err := cmd.CombinedOutput()
		if err != nil || strings.Contains(string(out), "connection refused") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	srv := config.Defaults()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	begin := make(chan time.Time, 1)
	orig := startKubeProxy
	startKubeProxy = func(ctx context.Context, _ []string) error {
		// kube-proxy starts right after kube-controller-manager.
		if err := waitPort(ctx, controllerPort(srv.HTTPSListenPort), nil); err != nil {
			return err
		}
		begin <- time.Now()
		cancel()
		return nil
	}
	t.Cleanup(func() { startKubeProxy = orig })
	rt, err := startServer(ctx, t, &srv)
	if err == nil {
		rt.Stop()
	}
	t.Logf("start returned %v, stopped in %s", err, time.Since(<-begin))
}
