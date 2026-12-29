package place

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/admission"
	"k8s.io/apiserver/pkg/admission/initializer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/klog/v2"
	"k8s.io/kubernetes/pkg/api/legacyscheme"
	core "k8s.io/kubernetes/pkg/apis/core"
	_ "k8s.io/kubernetes/pkg/apis/core/install" // register pod conversion
)

// PluginName is the admission plugin that assigns pods to this node.
const PluginName = "NodePlace"

// admittedFor is how long an assigned pod counts on its own. The pod is stored
// and in the cache long before that. Until then it can count twice, which only
// leaves another pod to the placement loop.
const admittedFor = 10 * time.Second

// plugin assigns a new pod that fits right away. It leaves every other pod to
// the placement loop, which also writes the event: at this point, the pod has
// no UID yet, and often no name. A pod that asks for a device or a host port is
// left to the loop too: only one place may give those away, or two pods get the
// same one.
type plugin struct {
	*admission.Handler
	nodeName string
	client   kubernetes.Interface
	nodes    corelisters.NodeLister
	pods     corelisters.PodLister

	mu       sync.Mutex
	admitted []admittedPod
}

// admittedPod is a pod this plugin assigned, which the cache may not have yet.
type admittedPod struct {
	pod *corev1.Pod
	at  time.Time
}

var (
	_ admission.MutationInterface                  = &plugin{}
	_ initializer.WantsExternalKubeClientSet       = &plugin{}
	_ initializer.WantsExternalKubeInformerFactory = &plugin{}
	_ admission.InitializationValidator            = &plugin{}
)

// Register adds PluginName to the apiserver admission set.
// order is the recommended plugin order; the returned order includes PluginName.
func Register(plugins *admission.Plugins, order []string, nodeName string) []string {
	plugins.Register(PluginName, func(_ io.Reader) (admission.Interface, error) {
		return newPlugin(nodeName), nil
	})
	if slices.Contains(order, PluginName) {
		return order
	}
	return append(order, PluginName)
}

func newPlugin(nodeName string) *plugin {
	return &plugin{
		Handler:  admission.NewHandler(admission.Create),
		nodeName: nodeName,
	}
}

func (p *plugin) SetExternalKubeClientSet(client kubernetes.Interface) {
	p.client = client
}

func (p *plugin) SetExternalKubeInformerFactory(factory informers.SharedInformerFactory) {
	nodes := factory.Core().V1().Nodes()
	pods := factory.Core().V1().Pods()
	p.nodes = nodes.Lister()
	p.pods = pods.Lister()
	p.SetReadyFunc(func() bool {
		return nodes.Informer().HasSynced() && pods.Informer().HasSynced()
	})
}

func (p *plugin) ValidateInitialization() error {
	if p.nodeName == "" {
		return errors.New("node name is empty")
	}
	if p.client == nil || p.nodes == nil || p.pods == nil {
		return errors.New("placement client is not initialized")
	}
	return nil
}

func (p *plugin) Admit(ctx context.Context, a admission.Attributes, o admission.ObjectInterfaces) error {
	if a.GetOperation() != admission.Create || a.GetSubresource() != "" {
		return nil
	}
	if a.GetResource().GroupResource() != corev1.Resource("pods") {
		return nil
	}
	obj := a.GetObject()
	current, ok := nodeNameOf(obj)
	if !ok || current != "" {
		return nil
	}
	if !p.WaitForReady() {
		return nil
	}
	pod, err := externalPod(obj, objectConvertor(o))
	if err != nil {
		return err
	}
	pod = pod.DeepCopy()
	if pod.Namespace == "" {
		pod.Namespace = a.GetNamespace()
	}
	if pod.Name == "" {
		pod.Name = a.GetName()
	}
	if needsExclusive(pod) {
		return nil
	}
	fits, err := p.place(pod, a.IsDryRun())
	if err != nil {
		klog.ErrorS(err, "read placement state", "pod", pod.Namespace+"/"+pod.Name)
		return nil
	}
	if !fits {
		return nil
	}
	if !a.IsDryRun() && p.client != nil {
		if err := markClaims(ctx, p.client, p.nodeName, pod); err != nil {
			klog.V(2).InfoS("defer pod placement", "pod", pod.Namespace+"/"+pod.Name, "err", err)
			return nil
		}
	}
	setNodeName(obj, p.nodeName)
	return nil
}

// place reports whether pod fits beside the pods on the node and those just
// admitted. Pods that are created together would otherwise all get the same
// free CPU, memory or place on the node.
func (p *plugin) place(pod *corev1.Pod, dryRun bool) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	node, scheduled, err := p.snapshot()
	if err != nil {
		return false, err
	}
	now := time.Now()
	p.admitted = slices.DeleteFunc(p.admitted, func(item admittedPod) bool {
		return now.Sub(item.at) > admittedFor
	})
	for _, item := range p.admitted {
		scheduled = append(scheduled, item.pod)
	}
	if !decide(p.nodeName, pod, node, scheduled).assign {
		return false, nil
	}
	if !dryRun {
		assigned := pod.DeepCopy()
		assigned.Spec.NodeName = p.nodeName
		p.admitted = append(p.admitted, admittedPod{pod: assigned, at: now})
	}
	return true, nil
}

func (p *plugin) snapshot() (*corev1.Node, []*corev1.Pod, error) {
	if p.nodes == nil || p.pods == nil {
		return nil, nil, errors.New("placement cache is not initialized")
	}
	node, err := p.nodes.Get(p.nodeName)
	if apierrors.IsNotFound(err) {
		node, err = nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	pods, err := p.pods.List(labels.Everything())
	if err != nil {
		return nil, nil, err
	}
	return node, pods, nil
}

func nodeNameOf(obj runtime.Object) (string, bool) {
	switch pod := obj.(type) {
	case *corev1.Pod:
		return pod.Spec.NodeName, true
	case *core.Pod:
		return pod.Spec.NodeName, true
	default:
		return "", false
	}
}

func setNodeName(obj runtime.Object, name string) {
	switch pod := obj.(type) {
	case *corev1.Pod:
		pod.Spec.NodeName = name
	case *core.Pod:
		pod.Spec.NodeName = name
	}
}

func externalPod(obj runtime.Object, convertor runtime.ObjectConvertor) (*corev1.Pod, error) {
	if pod, ok := obj.(*corev1.Pod); ok {
		return pod, nil
	}
	if convertor == nil {
		convertor = legacyscheme.Scheme
	}
	out := &corev1.Pod{}
	if err := convertor.Convert(obj, out, nil); err != nil {
		return nil, fmt.Errorf("convert pod: %w", err)
	}
	return out, nil
}

func objectConvertor(o admission.ObjectInterfaces) runtime.ObjectConvertor {
	if o == nil {
		return nil
	}
	return o.GetObjectConvertor()
}
