//go:build linux

package edgelet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/eclipse-iofog/edgelet/internal/models"
	"github.com/eclipse-iofog/edgelet/internal/processmanager"
	"github.com/eclipse-iofog/edgelet/pkg/engine/edgelet/cri"
)

// shimGroupWait is how long a pod waits for another start in its shim group. A start takes
// well under a second, more on a slow device.
var shimGroupWait = 30 * time.Second

// shareShim puts the pod of a microservice into a shim group. Without a readable shim
// binary, each pod gets its own shim.
func (e *Engine) shareShim(pod *runtimeapi.PodSandboxConfig, ms *models.Microservice, runtimeHandler string) {
	group, ok := cri.ShimGroup(ms, runtimeHandler)
	if !ok {
		return
	}
	e.shimIDOnce.Do(func() {
		id, err := shimFileID(e.shimPath)
		if err != nil {
			log.Warnf("Microservices do not share shims: %v", err)
		}
		e.shimID = id
	})
	if e.shimID != "" {
		cri.SetShimGroup(pod, e.shimID, group)
	}
}

// runPodSandbox starts the pod sandbox. Pods of one shim group start one after another: the
// starts would race to create the shim, and one that loses can end up with an error or with
// a second shim that containerd does not find again after a restart.
func (e *Engine) runPodSandbox(ctx context.Context, pod *runtimeapi.PodSandboxConfig, runtimeHandler string) (string, error) {
	group := pod.GetAnnotations()[cri.AnnotationShimGroup]
	if group == "" {
		return e.criClient.RunPodSandbox(ctx, pod, runtimeHandler)
	}
	turn := e.shimGroupTurn(group)
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-time.After(shimGroupWait):
		// The race is rare. A start that hangs must not hold up its whole group.
		log.Warnf("Another pod of shim group %s still starts after %s, not waiting for it", group, shimGroupWait)
	}
	// A drain can have begun during the wait.
	if err := processmanager.ErrIfDataPlaneDrainHold(); err != nil {
		return "", err
	}
	id, err := e.criClient.RunPodSandbox(ctx, pod, runtimeHandler)
	if err != nil && shimHasEnded(err) {
		// A shim ends with its last pod, also when a new pod has just joined it. The
		// second attempt gets a new shim.
		log.Infof("The shim of group %s ended while a pod joined it, starting the pod again", group)
		return e.criClient.RunPodSandbox(ctx, pod, runtimeHandler)
	}
	return id, err
}

// shimHasEnded reports whether containerd lost the connection to a shim, or could not
// connect to it.
func shimHasEnded(err error) bool {
	return strings.Contains(err.Error(), "ttrpc: closed") || strings.Contains(err.Error(), "failed to create TTRPC connection")
}

// shimGroupTurn returns the channel that is full while a pod of the group starts.
func (e *Engine) shimGroupTurn(group string) chan struct{} {
	e.shimGroupMu.Lock()
	defer e.shimGroupMu.Unlock()
	turn, ok := e.shimGroupTurns[group]
	if !ok {
		turn = make(chan struct{}, 1)
		if e.shimGroupTurns == nil {
			e.shimGroupTurns = map[string]chan struct{}{}
		}
		e.shimGroupTurns[group] = turn
	}
	return turn
}

// shimFileID identifies the content of a shim binary.
func shimFileID(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- fixed path of the embedded shim
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}
