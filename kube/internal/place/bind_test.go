package place

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
)

func TestSyncReportsWaitingPod(t *testing.T) {
	pod := plainPod()
	pod.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "other"}
	c, _, events := syncController(t, readyNode(), pod)
	syncPod(t, c, "app")
	want := "Warning FailedScheduling NodeSelector: node selector kubernetes.io/hostname=other"
	if got := nextEvent(events); got != want {
		t.Fatalf("event %q", got)
	}
	syncPod(t, c, "app")
	if got := nextEvent(events); got != "" {
		t.Fatalf("same reason again: event %q", got)
	}
	last := c.reported[pod.UID]
	last.at = time.Now().Add(-eventInterval)
	c.reported[pod.UID] = last
	syncPod(t, c, "app")
	if got := nextEvent(events); got != want {
		t.Fatalf("after the interval: event %q", got)
	}
}

func TestSyncReportsNewReason(t *testing.T) {
	pod := resourcePod("app", gpu, "1")
	c, pods, events := syncController(t, resourceNode(gpu, "1"), pod)
	if err := pods.Add(onNode(resourcePod("neighbor", gpu, "1"))); err != nil {
		t.Fatal(err)
	}
	syncPod(t, c, "app")
	if got, want := nextEvent(events), "Warning FailedScheduling InsufficientResources: insufficient example.com/gpu"; got != want {
		t.Fatalf("event %q", got)
	}
	node := resourceNode(gpu, "1")
	node.Spec.Unschedulable = true
	c.nodes = nodeLister(t, node)
	syncPod(t, c, "app")
	if got, want := nextEvent(events), "Warning FailedScheduling Cordoned: node node-a is unschedulable"; got != want {
		t.Fatalf("event %q", got)
	}
}

func TestSyncReportsSchedulingGate(t *testing.T) {
	pod := plainPod()
	pod.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "example.com/hold"}}
	c, _, events := syncController(t, readyNode(), pod)
	syncPod(t, c, "app")
	if got, want := nextEvent(events), "Warning SchedulingGates scheduling gate example.com/hold"; got != want {
		t.Fatalf("event %q", got)
	}
}

func TestSyncIgnoresOtherScheduler(t *testing.T) {
	pod := plainPod()
	pod.Spec.SchedulerName = "custom-scheduler"
	c, _, events := syncController(t, readyNode(), pod)
	syncPod(t, c, "app")
	if got := nextEvent(events); got != "" {
		t.Fatalf("event %q", got)
	}
	if len(c.bound) != 0 {
		t.Fatal("bound a pod of another scheduler")
	}
}

// Two pods wait for one device. The cache does not show the first binding when
// the second pod is checked.
func TestSyncBindsOnePodPerFreeResource(t *testing.T) {
	first, second := resourcePod("first", gpu, "1"), resourcePod("second", gpu, "1")
	c, pods, events := syncController(t, resourceNode(gpu, "1"), first, second)
	syncPod(t, c, "first")
	if _, ok := c.bound[first.UID]; !ok {
		t.Fatal("first pod is not bound")
	}
	syncPod(t, c, "second")
	if _, ok := c.bound[second.UID]; ok {
		t.Fatal("second pod is bound to a resource in use")
	}
	if nextEvent(events) == "" {
		t.Fatal("no event for the second pod")
	}

	// The cache catches up: the first pod still counts, once.
	if err := pods.Update(onNode(first.DeepCopy())); err != nil {
		t.Fatal(err)
	}
	syncPod(t, c, "second")
	if len(c.bound) != 0 {
		t.Fatalf("bound %v", c.bound)
	}

	// The first pod is gone, so the second one gets the resource.
	if err := pods.Delete(first); err != nil {
		t.Fatal(err)
	}
	syncPod(t, c, "second")
	if _, ok := c.bound[second.UID]; !ok {
		t.Fatal("second pod is not bound")
	}
}

func TestSyncDoesNotCountFailedBinding(t *testing.T) {
	c, _, _ := syncController(t, readyNode(), plainPod())
	client, ok := c.client.(*fake.Clientset)
	if !ok {
		t.Fatalf("client %T", c.client)
	}
	client.PrependReactor("create", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(context.DeadlineExceeded)
	})
	if err := c.sync(context.Background(), "default/app"); err == nil {
		t.Fatal("no error")
	}
	if len(c.bound) != 0 {
		t.Fatalf("bound %v", c.bound)
	}
}

// The event names the pod by UID, which kubectl describe searches for.
func TestRunWritesEvent(t *testing.T) {
	pod := plainPod()
	pod.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "other"}
	client := fake.NewClientset(readyNode(), pod)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, client, "node-a") }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		list, err := client.CoreV1().Events("default").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Items) == 0 {
			continue
		}
		event := list.Items[0]
		if event.Reason != eventFailedScheduling || event.InvolvedObject.UID != pod.UID || event.InvolvedObject.Name != pod.Name {
			t.Fatalf("event %#v", event)
		}
		if event.ReportingController != eventSource {
			t.Fatalf("reporting controller %q", event.ReportingController)
		}
		return
	}
	t.Fatal("no event")
}

// syncController returns a controller whose pod cache changes only when the
// test changes it.
func syncController(t *testing.T, node *corev1.Node, waiting ...*corev1.Pod) (*controller, cache.Indexer, chan string) {
	t.Helper()
	client := fake.NewClientset()
	pods := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, pod := range waiting {
		if err := client.Tracker().Add(pod); err != nil {
			t.Fatal(err)
		}
		if err := pods.Add(pod); err != nil {
			t.Fatal(err)
		}
	}
	events := record.NewFakeRecorder(10)
	return &controller{
		client:   client,
		nodeName: "node-a",
		pods:     corelisters.NewPodLister(pods),
		nodes:    nodeLister(t, node),
		events:   events,
		bound:    map[types.UID]*corev1.Pod{},
		reported: map[types.UID]report{},
	}, pods, events.Events
}

func nodeLister(t *testing.T, node *corev1.Node) corelisters.NodeLister {
	t.Helper()
	nodes := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	if err := nodes.Add(node); err != nil {
		t.Fatal(err)
	}
	return corelisters.NewNodeLister(nodes)
}

func syncPod(t *testing.T, c *controller, name string) {
	t.Helper()
	if err := c.sync(context.Background(), "default/"+name); err != nil {
		t.Fatal(err)
	}
}

func nextEvent(events chan string) string {
	select {
	case event := <-events:
		return event
	default:
		return ""
	}
}
