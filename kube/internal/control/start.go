package control

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/cleanup"
	"github.com/eclipse-iofog/edgelet-kube/internal/config"
	"github.com/eclipse-iofog/edgelet-kube/internal/datastore"
	"github.com/eclipse-iofog/edgelet-kube/internal/helm"
	"github.com/eclipse-iofog/edgelet-kube/internal/netpol"
	"github.com/eclipse-iofog/edgelet-kube/internal/network"
	"github.com/eclipse-iofog/edgelet-kube/internal/paths"
	"github.com/eclipse-iofog/edgelet-kube/internal/place"
	"github.com/eclipse-iofog/edgelet-kube/internal/servicelb"
	"github.com/eclipse-iofog/edgelet-kube/internal/stage"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Config selects the API processes started after the datastore is open.
type Config struct {
	// Server is the loaded server configuration.
	Server config.Server
	// CgroupDriver is the detected driver, the same one containerd got.
	CgroupDriver cgroup.Driver
	// Store is the open datastore. The API processes use its endpoint.
	Store *datastore.Store
	// CNIConfDir is the conflist directory. Empty uses the installed directory.
	CNIConfDir string
	// CNIBinDir is the CNI plugin directory in the extracted bundle.
	// Empty uses the directory of this executable.
	CNIBinDir string
	// PodNetwork writes the conflist. Nil writes the bridge conflist.
	// The function does not wait on the apiserver.
	PodNetwork func(dir, podCIDR string) error
	// Manifests are additional YAML documents applied after the built-in addons.
	// Chart objects are supplied by the caller.
	Manifests []byte
	// Runtime returns once containerd and the imported images are ready for
	// kubelet. Nil starts kubelet and kube-controller-manager without waiting.
	Runtime func(ctx context.Context) error
}

// Runtime is the running API processes.
type Runtime struct {
	// Kubeconfig is the admin client file.
	Kubeconfig string

	// cancel stops all processes except the API server, and stopAPI stops that.
	cancel  context.CancelFunc
	stopAPI context.CancelFunc
	// clients are all processes except the API server.
	clients sync.WaitGroup
	api     sync.WaitGroup

	// failed receives the reason when a component ended that must keep running.
	failed chan error

	mu      sync.Mutex
	running map[string]struct{}
}

// components is the number of processes that Start launches at most.
const components = 9

// Failed receives an error when a component ends without a stop. The server
// cannot start one component again, so the caller ends the server and leaves
// the restart to the init system.
func (r *Runtime) Failed() <-chan error {
	return r.failed
}

const (
	// stopTimeout limits a stop.
	stopTimeout = 20 * time.Second
	// clientsStopTimeout is the part of it before the API server stops.
	clientsStopTimeout = 10 * time.Second
)

// Stop asks the API processes to exit and waits for them to return. The API
// server stops last: kube-controller-manager ends this process when it cannot
// reach the API server while it creates its controllers.
func (r *Runtime) Stop() {
	if r == nil || r.cancel == nil {
		return
	}
	deadline := time.Now().Add(stopTimeout)
	r.cancel()
	returned(&r.clients, clientsStopTimeout)
	r.stopAPI()
	if !returned(&r.api, time.Until(deadline)) || !returned(&r.clients, time.Until(deadline)) {
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: still running after %s, stopping anyway: %s\n", stopTimeout, strings.Join(r.active(), ", "))
	}
	r.cancel = nil
}

// returned waits for the group and reports whether it ended within limit.
func returned(group *sync.WaitGroup, limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// Start runs kube-apiserver against the open datastore, writes the bridge
// conflist, then starts kube-controller-manager, kubelet, and kube-proxy.
// The last three start once Config.Runtime returns, which waits for containerd
// and the image import. Kubelet sets up its volume plugins once
// kube-controller-manager has created its controllers. The conflist write does not wait on the
// apiserver and finishes before kubelet creates a sandbox.
// Addon manifests are applied after those processes, once the apiserver is ready.
// The placement loop starts with kube-controller-manager and binds a pod that
// was left pending. The Helm controller starts after the addon apply, and only
// once the HelmChart API is served. The load balancer controller starts after
// the Helm controller and writes the node IP onto LoadBalancer Services.
// kube-proxy programs forwarding.
// The network policy controller starts before kubelet, so that after a reboot
// the pods meet the policies as early as possible. When it is disabled, the
// rules of an earlier start are removed instead.
// When servicelb is disabled, the load balancer does not start and those
// Services stay pending. When the Helm controller is disabled, its CRD is not
// applied, chart objects are not staged, and the controller does not start.
// The cluster issuers are applied after the chart objects and retry until
// cert-manager serves its CRDs. selfsigned is written whenever cert-manager
// is staged. An empty email writes no letsencrypt-prod.
// The end of ctx does not stop kube-apiserver. The caller calls Stop, and
// Start itself stops everything when it returns an error. Failed of the
// returned Runtime names a component that ends later.
func Start(ctx context.Context, cfg Config) (*Runtime, error) {
	rest.SetDefaultWarningHandlerWithContext(&warningsOnce{})
	if err := requireServer(cfg.Server); err != nil {
		return nil, err
	}
	thisNode, err := NodeName(cfg.Server)
	if err != nil {
		return nil, err
	}
	if cfg.Store == nil || cfg.Store.Endpoint == "" {
		return nil, errors.New("datastore endpoint is empty")
	}
	encPath, err := encryptionConfig(cfg.Server)
	if err != nil {
		return nil, err
	}
	advertise, err := advertiseAddress(cfg.Server)
	if err != nil {
		return nil, err
	}
	address, err := nodeIP(cfg.Server)
	if err != nil {
		return nil, err
	}
	paths, err := ensureCerts(cfg.Server)
	if err != nil {
		return nil, err
	}
	kArgs, err := kubeletArgs(cfg.Server, cfg.CgroupDriver, address, paths, cfg.CNIConfDir, cfg.CNIBinDir)
	if err != nil {
		return nil, err
	}
	pArgs, err := kubeProxyArgs(cfg.Server, address, paths)
	if err != nil {
		return nil, err
	}
	apiCtx, stopAPI := context.WithCancel(context.WithoutCancel(ctx))
	ctx, cancel := context.WithCancel(ctx)
	rt := &Runtime{Kubeconfig: paths.AdminKubeconfig, cancel: cancel, stopAPI: stopAPI, failed: make(chan error, components)}
	stop := func(err error) (*Runtime, error) {
		rt.Stop()
		return nil, err
	}
	rt.launchIn(apiCtx, &rt.api, "kube-apiserver", func(ctx context.Context) error {
		return runAPIServer(ctx, thisNode, apiServerArgs(cfg.Server, cfg.Store.Endpoint, advertise, encPath, paths))
	})
	write := cfg.PodNetwork
	if write == nil {
		write = network.Write
	}
	if err := write(flagValue(kArgs, "cni-conf-dir"), cfg.Server.NodePodCIDR); err != nil {
		return stop(err)
	}
	if err := waitReady(ctx, paths.AdminKubeconfig, rt.failed); err != nil {
		return stop(err)
	}
	// The controllers would mark the node NotReady while a long import holds
	// kubelet back, and later evict its pods.
	if cfg.Runtime != nil {
		if err := cfg.Runtime(ctx); err != nil {
			return stop(err)
		}
	}
	controllerListen := controllerPort(cfg.Server.HTTPSListenPort)
	controllerArgs, err := controllerManagerArgs(cfg.Server, cfg.Store.LeaderElect, controllerListen, paths)
	if err != nil {
		return stop(err)
	}
	rt.launch(ctx, "kube-controller-manager", func(ctx context.Context) error {
		return runControllerManager(ctx, controllerArgs)
	})
	adminKubeconfig := paths.AdminKubeconfig
	rt.launch(ctx, "placement", func(ctx context.Context) error {
		return place.Run(ctx, adminKubeconfig, thisNode)
	})
	if err := applyBundledPath(cfg.Server.PreferBundledBin, flagValue(kArgs, "cni-bin-dir")); err != nil {
		return stop(err)
	}
	rt.launchTask(ctx, "network-policy", networkPolicy(cfg.Server, adminKubeconfig, thisNode))
	rt.launch(ctx, "kubelet", func(ctx context.Context) error {
		return startKubelet(ctx, kArgs, func() {
			waitControllers(ctx, adminKubeconfig, controllerListen)
		})
	})
	rt.launch(ctx, "kube-proxy", func(ctx context.Context) error {
		return startKubeProxy(ctx, pArgs)
	})
	if err := waitPort(ctx, controllerListen, rt.failed); err != nil {
		return stop(err)
	}
	if err := stage.Apply(ctx, paths.AdminKubeconfig, cfg.Server, cfg.Manifests); err != nil {
		return stop(err)
	}
	if !cfg.Server.DisableHelmController {
		kubeconfig := paths.AdminKubeconfig
		server := cfg.Server
		elect := cfg.Store.LeaderElect
		rt.launch(ctx, "helm-controller", func(ctx context.Context) error {
			return startHelm(ctx, kubeconfig, server, elect)
		})
	}
	if !addonDisabled(cfg.Server.Disable, "servicelb") {
		rt.launch(ctx, "servicelb", func(ctx context.Context) error {
			return startLoadBalancer(ctx, paths.AdminKubeconfig, address)
		})
	}
	kubeconfig := paths.AdminKubeconfig
	server := cfg.Server
	rt.launchTask(ctx, "cluster-issuer", func(ctx context.Context) error {
		return stage.ApplyIssuer(ctx, kubeconfig, server)
	})
	return rt, nil
}

// startLoadBalancer runs the in-process controller.
var startLoadBalancer = servicelb.Run

// networkPolicy enforces the policies, or removes the rules of an earlier
// start when that is disabled.
func networkPolicy(srv config.Server, kubeconfig, node string) func(context.Context) error {
	if srv.DisableNetworkPolicy {
		return removePolicies
	}
	return func(ctx context.Context) error {
		startPolicies(ctx, netpol.Config{
			Kubeconfig:  kubeconfig,
			Node:        node,
			ServiceCIDR: srv.ServiceCIDR,
			NodePorts:   srv.ServiceNodePortRange,
			Log:         os.Stderr,
		})
		return nil
	}
}

// startPolicies runs the network policy controller.
var startPolicies = netpol.Run

// removePolicies removes the rules of the network policy controller. The
// server works with them too, so a failure only goes to the log.
var removePolicies = func(ctx context.Context) error {
	if err := cleanup.RemovePolicies(ctx); err != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: error: disable-network-policy is set, but old rules stay active: %v\n", err)
	}
	return nil
}

// startHelm runs the in-process Helm controller after its CRD is applied.
var startHelm = helm.Run

func addonDisabled(names []string, name string) bool {
	for _, item := range names {
		if item == name {
			return true
		}
	}
	return false
}

// active are the launched processes that have not returned.
func (r *Runtime) active() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.running))
}

// launch runs a component that has to run until ctx ends. Its end before that
// is logged and sent to Failed.
func (r *Runtime) launch(ctx context.Context, name string, run func(context.Context) error) {
	r.launchIn(ctx, &r.clients, name, run)
}

func (r *Runtime) launchIn(ctx context.Context, group *sync.WaitGroup, name string, run func(context.Context) error) {
	r.track(group, name, func() {
		err := recovered(ctx, run)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("ended without an error")
		}
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: error: %s ended, so the server stops: %v\n", name, err)
		select {
		case r.failed <- fmt.Errorf("%s: %w", name, err):
		default:
		}
	})
}

// launchTask runs work that may end while the server runs. A failure only goes
// to the log, because the API and the pods work without it.
func (r *Runtime) launchTask(ctx context.Context, name string, run func(context.Context) error) {
	r.track(&r.clients, name, func() {
		if err := recovered(ctx, run); err != nil && ctx.Err() == nil {
			_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: error: %s ended: %v\n", name, err)
		}
	})
}

// track lists the name as running until run returns.
func (r *Runtime) track(group *sync.WaitGroup, name string, run func()) {
	r.mu.Lock()
	if r.running == nil {
		r.running = map[string]struct{}{}
	}
	r.running[name] = struct{}{}
	r.mu.Unlock()
	group.Go(func() {
		defer func() {
			r.mu.Lock()
			delete(r.running, name)
			r.mu.Unlock()
		}()
		run()
	})
}

// recovered returns a panic of run as an error.
func recovered(ctx context.Context, run func(context.Context) error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("panic: %v", rec)
		}
	}()
	return run(ctx)
}

// encryptionConfig is the secrets encryption file when startup is allowed
// and the file exists. An empty path omits the apiserver flag.
func encryptionConfig(srv config.Server) (string, error) {
	enc, err := datastore.PrepareEncryption(srv.DataDir, srv.SecretsEncryption)
	if err != nil {
		return "", err
	}
	return enc.ProviderConfig, nil
}

// PreferBundledBin sets PATH before containerd starts.
// The bridge plugin is executed by that child and locates iptables from the child's PATH.
// When prefer is true, the bundled aux directory comes first.
func PreferBundledBin(prefer bool) error {
	return applyBundledPath(prefer, "")
}

// applyBundledPath sets PATH for kubelet, kube-proxy, and the containerd child.
// prefer puts the bundle aux directory first. iptables, iptables-save, and
// iptables-restore there name xtables-nft-multi.
func applyBundledPath(prefer bool, cniBinDir string) error {
	_, bin, err := cniDirs("", cniBinDir)
	if err != nil {
		return err
	}
	path := (paths.Layout{BundledBin: filepath.Join(bin, "aux")}).BinPath(prefer, os.Getenv("PATH"))
	return os.Setenv("PATH", path)
}

func requireServer(srv config.Server) error {
	if srv.ClusterCIDR == "" || srv.ServiceCIDR == "" || srv.ClusterDomain == "" || srv.NodePodCIDR == "" {
		return errors.New("cluster network is not configured")
	}
	if srv.BindAddress == "" || srv.HTTPSListenPort == 0 {
		return errors.New("API bind address is not configured")
	}
	return nil
}

func waitReady(ctx context.Context, kubeconfig string, errCh <-chan error) error {
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		last = readyz(ctx, kubeconfig)
		if last == nil {
			return nil
		}
		select {
		case err := <-errCh:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("kube-apiserver did not become ready: %w", last)
		case <-ticker.C:
		}
	}
}

// controllersWait limits how long the kubelet volume plugins are held back. With leader election a
// lease left by the previous process can take longer to expire than a start.
var controllersWait = 30 * time.Second

// waitControllers returns once kube-controller-manager has created its
// controllers. Its volume controllers and kubelet set the same package
// variable in k8s.io/kubernetes/pkg/volume/csi, and the controllers set it
// without a node name. When they set it last, kubelet cannot create its CSINode
// and the node stays NotReady, so the kubelet volume plugins come after them.
func waitControllers(ctx context.Context, kubeconfig string, port int) {
	if err := controllersCreated(ctx, kubeconfig, port); err != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintf(os.Stderr, "edgelet-kube: starting kubelet without waiting for the controllers: %v\n", err)
	}
}

func controllersCreated(ctx context.Context, kubeconfig string, port int) error {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	cfg.Host = "https://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	cfg.Timeout = 5 * time.Second
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	deadline := time.NewTimer(controllersWait)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		// A failing check answers with an error status and the same list.
		body, err := client.Discovery().RESTClient().Get().AbsPath("/healthz").Param("verbose", "true").DoRaw(ctx)
		if controllersListed(body) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			if err == nil {
				err = errors.New("its health answer lists none")
			}
			return fmt.Errorf("kube-controller-manager has no controllers after %s: %w", controllersWait, err)
		case <-ticker.C:
		}
	}
}

// controllersListed reports whether a verbose health answer names a controller.
// The checks of all controllers are added together after the last one is created.
func controllersListed(body []byte) bool {
	for line := range strings.Lines(string(body)) {
		name, found := strings.CutPrefix(line, "[+]")
		if !found {
			name, found = strings.CutPrefix(line, "[-]")
		}
		name, _, _ = strings.Cut(strings.TrimSpace(name), " ")
		if found && strings.HasSuffix(name, "-controller") {
			return true
		}
	}
	return false
}

// waitPort returns once kube-controller-manager listens on port.
func waitPort(ctx context.Context, port int, errCh <-chan error) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	var last error
	for {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		last = err
		select {
		case err := <-errCh:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("kube-controller-manager: port %d did not open: %w", port, last)
		case <-ticker.C:
		}
	}
}

func readyz(ctx context.Context, kubeconfig string) error {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return err
	}
	cfg.Timeout = 5 * time.Second
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	body, err := client.Discovery().RESTClient().Get().AbsPath("/readyz").DoRaw(ctx)
	if err != nil {
		return err
	}
	if string(body) != "ok" && len(body) == 0 {
		return errors.New("readyz returned an empty body")
	}
	return nil
}
