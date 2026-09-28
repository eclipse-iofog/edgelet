package processmanager

// A container refused by signature admission: not
// retried at once, reported with its reason, and tried again after a back-off
// instead of never.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/statusreporter"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/eclipse-iofog/edgelet/pkg/engine"
)

func deniedTestPM(ms *models.Microservice) (*ProcessManager, *lifecycleTestEngine) {
	eng := &lifecycleTestEngine{} // no container: the refused one was never created
	cm := NewContainerManager(eng, &lifecycleTestMSM{registry: &models.Registry{}}, "docker")
	cm.logger = logging.NewModuleLogger("test-container-manager")
	return &ProcessManager{
		engineName:          "docker",
		ctx:                 context.Background(),
		logger:              logging.NewModuleLogger(ProcessManagerModuleName),
		microserviceManager: &invariantMicroserviceManager{microservice: ms},
		containerManager:    cm,
		engine:              eng,
		taskQueue:           NewTaskQueue(10),
	}, eng
}

func refusal() error {
	return fmt.Errorf("%w for microservice ms-app: admission: fleet-app:1.3-unsigned@sha256:aa: image is not signed", engine.ErrAdmissionDenied)
}

func TestAdmissionRefusal_FailsAtOnceWithItsReason(t *testing.T) {
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	captureEvents(t)
	ms := models.NewMicroservice("ms-app", "fleet-app:1.3-unsigned")
	ms.SetIsUpdating(true)
	pm, _ := deniedTestPM(ms)

	if !pm.parkAdmissionDenied(NewContainerTask(TaskActionAdd, "ms-app"), refusal()) {
		t.Fatal("an admission refusal must be handled here, not by the quick retries")
	}
	if pm.taskQueue.Size() != 0 {
		t.Fatal("a refused ADD must not go back into the queue")
	}
	st := statusreporter.GetInstance().GetProcessManagerStatus().GetMicroserviceStatus("ms-app")
	if st == nil || st.Status != models.MicroserviceStateFailed {
		t.Fatalf("the microservice must read FAILED, got %+v", st)
	}
	if st.ErrorMessage == nil || !strings.Contains(*st.ErrorMessage, "image is not signed") ||
		!strings.Contains(*st.ErrorMessage, "next attempt in 1m0s") {
		t.Fatalf("the status must say why and when, got %v", st.ErrorMessage)
	}
	if ms.GetIsUpdating() {
		t.Fatal("the in-flight lock must be released")
	}

	if pm.parkAdmissionDenied(NewContainerTask(TaskActionAdd, "ms-app"), errors.New("pull failed: connection refused")) {
		t.Fatal("any other failure keeps the quick retries")
	}
}

func TestAdmissionRefusal_BackOffDoublesUpToItsCap(t *testing.T) {
	t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
	captureEvents(t)
	pm, _ := deniedTestPM(models.NewMicroservice("ms-app", "img"))
	var got []time.Duration
	for i := 0; i < 7; i++ {
		pm.parkAdmissionDenied(NewContainerTask(TaskActionAdd, "ms-app"), refusal())
		got = append(got, pm.deniedRetry["ms-app"].delay)
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("back-off %v, want %v", got, want)
		}
	}
}

// The reconciler never re-adds a FAILED microservice on its own -- except one
// refused by admission, once its back-off is over.
func TestReconcile_RefusedMicroserviceTriedAgainAfterItsBackOff(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused bool
		due     bool
		queued  int
	}{
		{"refused, back-off running: wait", true, false, 0},
		{"refused, back-off over: try again", true, true, 1},
		{"failed for another reason: left alone, as before", false, false, 0},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { statusreporter.GetInstance().ResetProcessManagerStatus() })
			captureEvents(t)
			ms := models.NewMicroservice("ms-app", "fleet-app:1.3-unsigned")
			pm, _ := deniedTestPM(ms)
			statusreporter.GetInstance().UpdateProcessManagerStatus(func(s *models.ProcessManagerStatus) {
				s.SetMicroservicesState("ms-app", models.MicroserviceStateFailed)
			})
			if tc.refused {
				next := time.Now().Add(time.Hour)
				if tc.due {
					next = time.Now().Add(-time.Second)
				}
				pm.deniedRetry = map[string]deniedBackoff{"ms-app": {next: next, delay: time.Minute}}
			}

			pm.handleLatestMicroservices(&reconcileCycleStats{})

			if got := pm.taskQueue.Size(); got != tc.queued {
				t.Fatalf("queued %d tasks, want %d", got, tc.queued)
			}
			if tc.queued == 1 {
				task, _ := pm.taskQueue.TryGet()
				if task.Action != TaskActionAdd {
					t.Fatalf("expected an ADD, got %s", task.Action)
				}
			}
		})
	}
}
