package control

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
)

// logBuffer collects the log of components that run at the same time.
type logBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

func captureLog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	klog.LogToStderr(false)
	klog.SetOutput(logged)
	t.Cleanup(func() {
		klog.SetOutput(io.Discard)
		klog.LogToStderr(true)
	})
	return logged
}

const warningsChecked = "warnings-checked"

// The API server reads the Endpoints of its own Service every 10 seconds, and
// each answer has the same warning.
func TestServerLogsWarningOnce(t *testing.T) {
	// The API processes can be started once in a process.
	if os.Getenv("EDGELET_KUBE_WARNINGS") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestServerLogsWarningOnce$", "-test.count=1", "-test.timeout=4m")
		cmd.Env = append(os.Environ(), "EDGELET_KUBE_WARNINGS=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), warningsChecked) {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	logged := captureLog(t)
	srv := config.Defaults()
	rt := bootServer(t, &srv)
	client := kubeClient(t, rt.Kubeconfig).kube
	for range 3 {
		if _, err := client.CoreV1().Endpoints(metav1.NamespaceDefault).Get(t.Context(), "kubernetes", metav1.GetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logged.String(), "Warning: v1 Endpoints is deprecated"); n != 1 {
		t.Fatalf("the warning was logged %d times, want 1\n%s", n, logged)
	}
	fmt.Println(warningsChecked)
}

func TestWarningsOnce(t *testing.T) {
	logged := captureLog(t)
	handler := &warningsOnce{}
	warn := func(code int, text string) {
		handler.HandleWarningHeaderWithContext(t.Context(), code, "-", text)
	}
	count := func(text string) int {
		return strings.Count(logged.String(), "Warning: "+text+"\"")
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			warn(299, "first")
			warn(299, "second")
			warn(299, "")
			warn(199, "other code")
		})
	}
	wg.Wait()
	if first, second, all := count("first"), count("second"), strings.Count(logged.String(), "Warning: "); first != 1 || second != 1 || all != 2 {
		t.Fatalf("first %d, second %d, all %d\n%s", first, second, all, logged)
	}

	// The list does not grow without a limit. A text can then come again.
	for i := range maxWarnings {
		warn(299, fmt.Sprintf("object %d", i))
		if len(handler.logged) > maxWarnings {
			t.Fatalf("%d texts are kept", len(handler.logged))
		}
	}
	warn(299, "first")
	if n := count("first"); n != 2 {
		t.Fatalf("logged %d times after the list was full, want 2", n)
	}
}
