package cleanup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	runtimev1 "k8s.io/cri-api/pkg/apis/runtime/v1"
)

const (
	// graceKey is the annotation in which kubelet keeps the grace period of a
	// pod, in seconds.
	graceKey = "io.kubernetes.pod.terminationGracePeriod"
	// defaultGrace is the Kubernetes default. It is used without the annotation.
	defaultGrace = 30 * time.Second
	// sandboxTimeout limits the network teardown of one pod.
	sandboxTimeout = 15 * time.Second
	// removeTimeout is the same limit with Remove. The teardown of many pods is
	// slow on a busy host, and nothing waits for it as at a host shutdown.
	removeTimeout = 90 * time.Second
	// answerTime is added to a grace period, so that containerd can answer
	// after it has killed the container.
	answerTime = 10 * time.Second
)

// Runtime is the part of the container runtime API that StopPods uses.
type Runtime interface {
	runtimev1.RuntimeServiceClient
}

// Pods is how StopPods treats the pods.
type Pods struct {
	// Runtime is the running containerd.
	Runtime Runtime
	// MaxGrace limits the grace period of a pod.
	MaxGrace time.Duration
	// Remove removes the pods and their log files as well.
	Remove bool
	// LogDir is the directory with the pod logs and the links to them. It is
	// used with Remove.
	LogDir string
	// Log receives one line.
	Log io.Writer
}

// StopPods stops every pod. Each container gets the grace period of its pod.
// preStop hooks do not run, because kubelet runs them. Kubelet must not be
// running: it would start the containers again.
func (p Pods) StopPods(ctx context.Context) error {
	pods, err := p.Runtime.ListPodSandbox(ctx, &runtimev1.ListPodSandboxRequest{})
	if err != nil {
		return fmt.Errorf("list pods: %w", err)
	}
	containers, err := p.Runtime.ListContainers(ctx, &runtimev1.ListContainersRequest{
		Filter: &runtimev1.ContainerFilter{State: &runtimev1.ContainerStateValue{State: runtimev1.ContainerState_CONTAINER_RUNNING}},
	})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	byPod := map[string][]*runtimev1.Container{}
	for _, item := range containers.GetContainers() {
		byPod[item.GetPodSandboxId()] = append(byPod[item.GetPodSandboxId()], item)
	}
	var group sync.WaitGroup
	failures := make(chan error, len(pods.GetItems()))
	count := 0
	for _, pod := range pods.GetItems() {
		if !p.Remove && pod.GetState() != runtimev1.PodSandboxState_SANDBOX_READY && len(byPod[pod.GetId()]) == 0 {
			continue
		}
		if pod.GetState() == runtimev1.PodSandboxState_SANDBOX_READY {
			count++
		}
		group.Go(func() {
			if err := p.stopPod(ctx, pod, byPod[pod.GetId()]); err != nil {
				failures <- fmt.Errorf("pod %s/%s: %w", pod.GetMetadata().GetNamespace(), pod.GetMetadata().GetName(), err)
			}
		})
	}
	_, _ = fmt.Fprintf(p.Log, "edgelet-kube: stopping %d pods\n", count)
	group.Wait()
	close(failures)
	var all []error
	for err := range failures {
		all = append(all, err)
	}
	return errors.Join(all...)
}

func (p Pods) stopPod(ctx context.Context, pod *runtimev1.PodSandbox, containers []*runtimev1.Container) error {
	var group sync.WaitGroup
	failures := make([]error, len(containers))
	for i, item := range containers {
		group.Go(func() {
			grace := min(gracePeriod(item.GetAnnotations()), p.MaxGrace)
			call, cancel := context.WithTimeout(ctx, grace+answerTime)
			defer cancel()
			_, err := p.Runtime.StopContainer(call, &runtimev1.StopContainerRequest{ContainerId: item.GetId(), Timeout: int64(grace / time.Second)})
			if err != nil {
				failures[i] = fmt.Errorf("stop container %s: %w", item.GetMetadata().GetName(), err)
			}
		})
	}
	group.Wait()
	limit := sandboxTimeout
	if p.Remove {
		limit = removeTimeout
	}
	call, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// Stopping the sandbox kills what is left in it and removes its network.
	if _, err := p.Runtime.StopPodSandbox(call, &runtimev1.StopPodSandboxRequest{PodSandboxId: pod.GetId()}); err != nil {
		return errors.Join(errors.Join(failures...), fmt.Errorf("stop sandbox: %w", err))
	}
	if !p.Remove {
		return nil
	}
	if _, err := p.Runtime.RemovePodSandbox(call, &runtimev1.RemovePodSandboxRequest{PodSandboxId: pod.GetId()}); err != nil {
		return fmt.Errorf("remove sandbox: %w", err)
	}
	name := pod.GetMetadata()
	return removeLogs(p.LogDir, filepath.Join(p.LogDir, "pods", name.GetNamespace()+"_"+name.GetName()+"_"+name.GetUid()))
}

// removeLogs removes the log directory of a pod and the links to its files.
// Kubelet does the same for a deleted pod. dir is empty when the pod has none.
func removeLogs(root, dir string) error {
	if !strings.HasPrefix(dir, filepath.Join(root, "pods")+"/") {
		return nil
	}
	links, _ := filepath.Glob(filepath.Join(root, "containers", "*.log"))
	for _, link := range links {
		if target, err := os.Readlink(link); err == nil && strings.HasPrefix(target, dir+"/") {
			_ = os.Remove(link)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove logs: %w", err)
	}
	return nil
}

func gracePeriod(annotations map[string]string) time.Duration {
	seconds, err := strconv.ParseInt(annotations[graceKey], 10, 32)
	if err != nil || seconds < 0 {
		return defaultGrace
	}
	return time.Duration(seconds) * time.Second
}
