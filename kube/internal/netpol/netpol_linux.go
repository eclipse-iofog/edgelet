package netpol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/cloudnativelabs/kube-router/v2/pkg/controllers/netpol"
	"github.com/cloudnativelabs/kube-router/v2/pkg/healthcheck"
	"github.com/cloudnativelabs/kube-router/v2/pkg/options"
	"github.com/cloudnativelabs/kube-router/v2/pkg/svcip"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	// retryWait is the time between two tries to start the controller.
	retryWait = 10 * time.Second
	// nodeWait is the time between two looks at the node object.
	nodeWait = 500 * time.Millisecond
	// rulePeriod is how often the rules of this package are checked. The
	// controller checks its own rules as often.
	rulePeriod = 5 * time.Minute
)

// Run enforces the policies until ctx ends. The rules stay in the kernel then.
// Pods work without policies, so a problem is written to the log and does not
// stop the server.
func Run(ctx context.Context, cfg Config) {
	if err := checkKernel(ctx); err != nil {
		if ctx.Err() == nil {
			logf(cfg.Log, "error: NetworkPolicy objects have NO effect, because this host cannot enforce them: %v", err)
		}
		return
	}
	if err := createForwardChain(ctx); err != nil && ctx.Err() == nil {
		logf(cfg.Log, "error: %v", err)
	}
	refuse := func(ctx context.Context) error { return refuseUntranslated(ctx, cfg.ServiceCIDR) }
	// The controller drops a rule that is added while it rewrites its chains, so
	// the rule comes first. keepRules repeats the call and logs an error.
	_ = refuse(ctx)
	var group sync.WaitGroup
	group.Go(func() {
		keepRules(ctx, cfg.Log, "pods can reach each other over IPv6 link-local addresses, past every NetworkPolicy", BlockIPv6)
	})
	group.Go(func() {
		keepRules(ctx, cfg.Log, "calls from a pod to a Service without a ready pod hang", refuse)
	})
	defer group.Wait()
	for {
		err := enforce(ctx, cfg)
		if ctx.Err() != nil {
			return
		}
		logf(cfg.Log, "error: NetworkPolicy changes have no effect, trying again in %s: %v", retryWait, err)
		if !wait(ctx, retryWait) {
			return
		}
	}
}

// enforce runs the policy controller. It returns when ctx ends or the
// controller cannot be created.
func enforce(ctx context.Context, cfg Config) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	rest, err := clientcmd.BuildConfigFromFlags("", cfg.Kubeconfig)
	if err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(rest)
	if err != nil {
		return err
	}
	if err := waitNode(ctx, client, cfg.Node); err != nil {
		return err
	}
	opts := controllerOptions(cfg)
	factory := informers.NewSharedInformerFactory(client, 0)
	watched := watches{
		pods:       factory.Core().V1().Pods().Informer(),
		namespaces: factory.Core().V1().Namespaces().Informer(),
		policies:   factory.Networking().V1().NetworkPolicies().Informer(),
	}
	factory.Start(ctx.Done())
	defer factory.Shutdown()
	defer cancel()
	for kind, synced := range factory.WaitForCacheSync(ctx.Done()) {
		if !synced {
			return fmt.Errorf("list %s", kind)
		}
	}
	tables, sets, err := netpol.NewIPTablesHandlers(opts)
	if err != nil {
		return err
	}
	ranges, err := svcip.NewValidator(svcip.Config{ClusterIPCIDRs: opts.ClusterIPCIDRs, EnableIPv4: true})
	if err != nil {
		return err
	}
	controller, err := netpol.NewNetworkPolicyController(client, opts, watched, &sync.Mutex{}, nil, tables, sets, ranges, nil)
	if err != nil {
		return err
	}
	logf(cfg.Log, "enforcing NetworkPolicy objects")
	var group sync.WaitGroup
	group.Add(1) // Run calls Done
	beats := make(chan *healthcheck.ControllerHeartbeat)
	done := make(chan struct{})
	defer close(done)
	go drain(done, beats)
	controller.Run(beats, ctx.Done(), &group)
	group.Wait()
	return ctx.Err()
}

func controllerOptions(cfg Config) *options.KubeRouterConfig {
	opts := options.NewKubeRouterConfig()
	opts.ClusterIPCIDRs = []string{cfg.ServiceCIDR}
	opts.EnableIPv4, opts.EnableIPv6 = true, false
	opts.HostnameOverride = cfg.Node
	opts.NodePortRange = strings.ReplaceAll(cfg.NodePorts, "-", ":")
	opts.RunFirewall, opts.RunRouter, opts.RunServiceProxy = true, false, false
	opts.MetricsEnabled = false
	return opts
}

// waitNode returns once the node object has an address. The controller reads
// it one time, when it is created. After a restart it is there already.
func waitNode(ctx context.Context, client kubernetes.Interface, name string) error {
	for {
		node, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err == nil && hasAddress(node) {
			return nil
		}
		if !wait(ctx, nodeWait) {
			return ctx.Err()
		}
	}
}

func hasAddress(node *corev1.Node) bool {
	for _, address := range node.Status.Addresses {
		if address.Type == corev1.NodeInternalIP && address.Address != "" {
			return true
		}
	}
	return false
}

// drain reads the heartbeats of the controller, which waits for a reader also
// while it stops. done ends it.
func drain(done <-chan struct{}, beats <-chan *healthcheck.ControllerHeartbeat) {
	for {
		select {
		case <-beats:
		case <-done:
			return
		}
	}
}

// watches are the objects the controller reads.
type watches struct{ pods, namespaces, policies cache.SharedIndexInformer }

// Pods implements netpol.Informers.
func (w watches) Pods() cache.SharedIndexInformer { return w.pods }

// Namespaces implements netpol.Informers.
func (w watches) Namespaces() cache.SharedIndexInformer { return w.namespaces }

// NetworkPolicies implements netpol.Informers.
func (w watches) NetworkPolicies() cache.SharedIndexInformer { return w.policies }

// keepRules calls set now, and again when another program may have removed the
// rules. problem says in the log what is wrong while set fails.
func keepRules(ctx context.Context, log io.Writer, problem string, set func(context.Context) error) {
	var last string
	for {
		text := ""
		if err := set(ctx); err != nil && !errors.Is(err, context.Canceled) {
			text = err.Error()
		}
		if text != "" && text != last && ctx.Err() == nil {
			logf(log, "error: %s: %s", problem, text)
		}
		last = text
		if !wait(ctx, rulePeriod) {
			return
		}
	}
}

// wait reports whether the time passed before ctx ended.
func wait(ctx context.Context, limit time.Duration) bool {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func logf(log io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(log, "edgelet-kube: "+format+"\n", args...)
}
