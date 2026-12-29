package place

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/admission"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	core "k8s.io/kubernetes/pkg/apis/core"
)

func TestAdmitAssignsUnconstrainedPod(t *testing.T) {
	pod := plainPod()
	p := admitPlugin(t, readyNode())
	if err := p.Admit(context.Background(), podAttrs(pod, admission.Create), nil); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeName != "node-a" {
		t.Fatalf("nodeName %q", pod.Spec.NodeName)
	}
	if got := eventCount(t, p); got != 0 {
		t.Fatalf("events %d", got)
	}
}

func TestAdmitLeavesOtherHostnameUnbound(t *testing.T) {
	pod := plainPod()
	pod.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "other"}
	p := admitPlugin(t, readyNode())
	if err := p.Admit(context.Background(), podAttrs(pod, admission.Create), nil); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeName != "" {
		t.Fatalf("nodeName %q", pod.Spec.NodeName)
	}
	// The pod has no UID yet, so the placement loop writes the event.
	if got := eventCount(t, p); got != 0 {
		t.Fatalf("events %d", got)
	}
}

func TestAdmitCountsPodsJustAdmitted(t *testing.T) {
	p := admitPlugin(t, readyNode())
	create := func(dryRun bool) string {
		pod := requestedPod("600m", "")
		pod.Name, pod.UID = "", ""
		pod.GenerateName = "app-"
		if err := p.Admit(context.Background(), createAttrs(pod, admission.Create, dryRun), nil); err != nil {
			t.Fatal(err)
		}
		return pod.Spec.NodeName
	}
	if got := create(true); got != "node-a" {
		t.Fatalf("dry run: nodeName %q", got)
	}
	if got := create(false); got != "node-a" {
		t.Fatalf("first pod: nodeName %q", got)
	}
	if got := create(false); got != "" {
		t.Fatalf("second pod: nodeName %q", got)
	}
	p.admitted[0].at = time.Now().Add(-admittedFor - time.Second)
	if got := create(false); got != "node-a" {
		t.Fatalf("after the time limit: nodeName %q", got)
	}
}

func TestAdmitLeavesExclusiveResourcesToTheLoop(t *testing.T) {
	for name, pod := range map[string]*corev1.Pod{
		"device":     resourcePod("app", gpu, "1"),
		"huge pages": resourcePod("app", "hugepages-2Mi", "2Mi"),
		"host port":  hostPortPod("app", 80),
	} {
		t.Run(name, func(t *testing.T) {
			node := resourceNode(gpu, "1")
			node.Status.Allocatable["hugepages-2Mi"] = resource.MustParse("2Mi")
			p := admitPlugin(t, node)
			if err := p.Admit(context.Background(), podAttrs(pod, admission.Create), nil); err != nil {
				t.Fatal(err)
			}
			if pod.Spec.NodeName != "" {
				t.Fatalf("nodeName %q", pod.Spec.NodeName)
			}
			c, _, _ := syncController(t, node, pod)
			syncPod(t, c, "app")
			if len(c.bound) != 1 {
				t.Fatal("the loop did not bind the pod")
			}
		})
	}
}

func TestAdmitIgnoresOtherScheduler(t *testing.T) {
	pod := plainPod()
	pod.Spec.SchedulerName = "custom-scheduler"
	p := admitPlugin(t, readyNode())
	if err := p.Admit(context.Background(), podAttrs(pod, admission.Create), nil); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeName != "" {
		t.Fatalf("nodeName %q", pod.Spec.NodeName)
	}
	if got := eventCount(t, p); got != 0 {
		t.Fatalf("events %d", got)
	}
}

func TestAdmitSkipsUpdate(t *testing.T) {
	pod := plainPod()
	p := admitPlugin(t, readyNode())
	if err := p.Admit(context.Background(), podAttrs(pod, admission.Update), nil); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeName != "" {
		t.Fatalf("nodeName %q", pod.Spec.NodeName)
	}
}

func TestAdmitAssignsInternalPod(t *testing.T) {
	pod := &core.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "default"},
		Spec: core.PodSpec{
			Containers: []core.Container{{Name: "app", Image: "pause"}},
		},
	}
	p := admitPlugin(t, readyNode())
	if err := p.Admit(context.Background(), podAttrs(pod, admission.Create), nil); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.NodeName != "node-a" {
		t.Fatalf("nodeName %q", pod.Spec.NodeName)
	}
}

func TestRegisterAddsPlugin(t *testing.T) {
	plugins := admission.NewPlugins()
	order := Register(plugins, []string{"NodeRestriction"}, "node-a")
	found := false
	for _, name := range order {
		if name == PluginName {
			found = true
		}
	}
	if !found {
		t.Fatalf("order %v", order)
	}
	registered := plugins.Registered()
	found = false
	for _, name := range registered {
		if name == PluginName {
			found = true
		}
	}
	if !found {
		t.Fatalf("registered %v", registered)
	}
}

func admitPlugin(t *testing.T, node *corev1.Node, pods ...runtime.Object) *plugin {
	t.Helper()
	nodes := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	if err := nodes.Add(node); err != nil {
		t.Fatal(err)
	}
	podIndex := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, pod := range pods {
		if err := podIndex.Add(pod); err != nil {
			t.Fatal(err)
		}
	}
	p := newPlugin("node-a")
	p.nodes = corelisters.NewNodeLister(nodes)
	p.pods = corelisters.NewPodLister(podIndex)
	p.client = fake.NewClientset()
	return p
}

func podAttrs(pod runtime.Object, op admission.Operation) admission.Attributes {
	return createAttrs(pod, op, false)
}

func createAttrs(pod runtime.Object, op admission.Operation, dryRun bool) admission.Attributes {
	return admission.NewAttributesRecord(
		pod,
		nil,
		pod.GetObjectKind().GroupVersionKind(),
		"default",
		"",
		corev1.SchemeGroupVersion.WithResource("pods"),
		"",
		op,
		nil,
		dryRun,
		&user.DefaultInfo{Name: "admin"},
	)
}

func eventCount(t *testing.T, p *plugin) int {
	t.Helper()
	events, err := p.client.CoreV1().Events("default").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(events.Items)
}
