package cleanup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	containersv1 "github.com/containerd/containerd/api/services/containers/v1"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"github.com/eclipse-iofog/edgelet-kube/internal/cgroup"
	"github.com/eclipse-iofog/edgelet-kube/internal/network"
)

// taskDir is where containerd keeps one directory per container, below its
// state directory and the namespace.
const taskDir = "io.containerd.runtime.v2.task"

// logDirKey is the annotation of a sandbox with the log directory of the pod.
const logDirKey = "io.kubernetes.cri.sandbox-log-directory"

// leftoverGrace is how long a leftover container gets to stop.
const leftoverGrace = 10 * time.Second

// cniDir is where the network plugins keep the pod addresses in use.
const cniDir = "/var/lib/cni"

// NamespaceDir is where containerd and "ip netns" keep the network namespaces.
const NamespaceDir = "/run/netns"

// sharedState is where every containerd shim keeps its socket and the state of
// its runtime, whatever the state directory of containerd is.
const sharedState = "/run/containerd"

// podNamespace is the containerd namespace of the pods.
const podNamespace = "k8s.io"

// emptyDirs are directories that containerd, kubelet, and the server create.
// Another program can use some of them, so only empty ones are removed.
var emptyDirs = []string{
	filepath.Join(cgroup.Root, "kubepods"),
	filepath.Join(cgroup.Root, cgroup.ServerGroup),
	cniDir,
	NamespaceDir,
	"/usr/libexec/kubernetes",
	"/var/lib/kubelet",
	"/var/log/containers",
	"/var/log/pods",
}

// Host is what one server leaves on a host.
type Host struct {
	// Socket is the containerd socket. A shim names it in its arguments.
	Socket string
	// State is the containerd transient directory. It is removed.
	State string
	// Mounts are more directories below which everything is unmounted. The
	// directories stay.
	Mounts []string
	// PodCIDR is the pod network. The bridge is removed when its address is in it.
	// The firewall rules and addresses of the pods are found by it too.
	PodCIDR string
	// LogDir is the directory with the pod logs and the links to them.
	LogDir string
	// Log receives one line per finding.
	Log io.Writer
}

// Remove ends the containers and shims that StopPods could not stop, and
// removes the mounts, network namespaces, bridge, firewall rules, and cgroups
// of the pods. Every item is found by a path or an address of this server,
// because other container software can run on the same host. A failure does
// not stop the rest, and a second call continues where the first ended.
//
// known are the containers from before StopPods, from ReadTasks and
// StoredTasks. A pod whose network teardown did not finish has no task
// directory any more, but still a network namespace.
func Remove(ctx context.Context, host Host, known []Task) error {
	_, pods, err := net.ParseCIDR(host.PodCIDR)
	if err != nil {
		return fmt.Errorf("node pod network %q is not a network", host.PodCIDR)
	}
	leftovers := ReadTasks(host.State)
	failures := []error{endContainers(leftovers, host.Log), endShims(host.Socket, host.Log)}
	all := slices.Concat(leftovers, known, attachments(cniDir, pods))
	var namespaces []string
	for _, item := range all {
		namespaces = append(namespaces, item.netns)
		failures = append(failures, removeLogs(host.LogDir, item.logs))
		results, _ := filepath.Glob(filepath.Join(cniDir, "results", "*-"+item.id+"-*"))
		for _, result := range results {
			_ = os.Remove(result)
		}
		removeRuntimeState(item.id, host.Socket)
	}
	failures = append(failures, removeNamespaces(NamespaceDir, namespaces))
	clean := true
	for _, dir := range append([]string{host.State}, host.Mounts...) {
		if err := unmountBelow(dir); err != nil {
			clean = false
			failures = append(failures, err)
		}
	}
	failures = append(failures, removeBridge(pods), removeFirewall(ctx, pods, podChains(all)))
	removeAddresses(cniDir, pods)
	removeDeadSocket(ctx, "/var/lib/kubelet/device-plugins/kubelet.sock")
	unmountEmpty(NamespaceDir)
	for _, dir := range emptyDirs {
		removeEmpty(dir)
	}
	// The state directory names the leftovers, so it goes last. Removing a
	// directory with a mount in it would delete the mounted files.
	if err := errors.Join(failures...); err != nil || !clean {
		return err
	}
	return os.RemoveAll(host.State)
}

// Task is a container of a pod, or its sandbox.
type Task struct {
	id string
	// netns and logs are set for the sandbox of a pod. netns is empty when
	// the pod uses the host network.
	netns, logs string
}

// ReadTasks lists the containers that have a task directory.
func ReadTasks(state string) []Task {
	dirs, _ := filepath.Glob(filepath.Join(state, taskDir, "*", "*"))
	var found []Task
	for _, dir := range dirs {
		item := Task{id: filepath.Base(dir)}
		if strings.HasPrefix(item.id, ".") {
			continue
		}
		item.netns, item.logs = readSpec(filepath.Join(dir, "config.json"))
		found = append(found, item)
	}
	return found
}

// StoredTasks lists the containers in the database of containerd. A sandbox is
// there until its network namespace is gone, also when it stopped long ago and
// an earlier cleanup failed.
func StoredTasks(ctx context.Context, client containersv1.ContainersClient) ([]Task, error) {
	list, err := client.List(namespaces.WithNamespace(ctx, podNamespace), &containersv1.ListContainersRequest{})
	if err != nil {
		return nil, fmt.Errorf("list stored containers: %w", err)
	}
	var found []Task
	for _, item := range list.GetContainers() {
		task := Task{id: item.GetID()}
		task.netns, task.logs = parseSpec(item.GetSpec().GetValue())
		found = append(found, task)
	}
	return found, nil
}

// attachment is the part of a cached network result that attachments uses.
type attachment struct {
	ContainerID string           `json:"containerId"`
	NetworkName string           `json:"networkName"`
	NetNS       string           `json:"netns"`
	Result      attachmentResult `json:"result"`
}

type attachmentResult struct {
	IPs []attachmentAddress `json:"ips"`
}

type attachmentAddress struct {
	Address string `json:"address"`
}

// attachments lists the sandboxes that the network plugins still know. The
// plugins delete the result of a pod at the end of its teardown. Other
// software can use the same directory and network name, so the address decides.
func attachments(root string, pods *net.IPNet) []Task {
	files, _ := filepath.Glob(filepath.Join(root, "results", network.Name+"-*"))
	var found []Task
	for _, file := range files {
		body, err := os.ReadFile(file) // #nosec G304 -- result cache of the network plugins
		if err != nil {
			continue
		}
		var item attachment
		if json.Unmarshal(body, &item) != nil || item.NetworkName != network.Name || item.ContainerID == "" {
			continue
		}
		for _, address := range item.Result.IPs {
			if ip, _, err := net.ParseCIDR(address.Address); err == nil && pods.Contains(ip) {
				task := Task{id: item.ContainerID}
				if strings.Contains(item.NetNS, "/netns/") {
					task.netns = item.NetNS
				}
				found = append(found, task)
				break
			}
		}
	}
	return found
}

// containerSpec is the part of a container configuration that readSpec uses.
type containerSpec struct {
	Annotations map[string]string `json:"annotations"`
	Linux       linuxSpec         `json:"linux"`
}

type linuxSpec struct {
	Namespaces []namespace `json:"namespaces"`
}

type namespace struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// readSpec returns the network namespace file and the log directory named in
// a container configuration.
func readSpec(config string) (netns, logs string) {
	body, err := os.ReadFile(config) // #nosec G304 -- file in the containerd state directory
	if err != nil {
		return "", ""
	}
	return parseSpec(body)
}

func parseSpec(body []byte) (netns, logs string) {
	var spec containerSpec
	if json.Unmarshal(body, &spec) != nil {
		return "", ""
	}
	for _, item := range spec.Linux.Namespaces {
		// A container of the pod names the process of the sandbox instead.
		if item.Type == "network" && strings.Contains(item.Path, "/netns/") {
			netns = item.Path
		}
	}
	return netns, spec.Annotations[logDirKey]
}

// endContainers asks the processes of the containers to end, and kills those
// that remain.
func endContainers(items []Task, log io.Writer) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		_, _ = fmt.Fprintf(log, "edgelet-kube: ending the leftover container %s\n", item.id)
		ids = append(ids, item.id)
	}
	for _, pid := range processesIn(ids) {
		_ = unix.Kill(pid, unix.SIGTERM)
	}
	for wait := leftoverGrace; wait > 0 && len(processesIn(ids)) > 0; wait -= 200 * time.Millisecond {
		time.Sleep(200 * time.Millisecond)
	}
	for range 25 {
		pids := processesIn(ids)
		if len(pids) == 0 {
			return nil
		}
		for _, pid := range pids {
			_ = unix.Kill(pid, unix.SIGKILL)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("a container process does not end")
}

// processesIn lists the processes in the cgroups of these containers. The
// cgroup name of a container holds its id with every driver.
func processesIn(ids []string) []int {
	return findProcesses("cgroup", func(body string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(body, id) })
	})
}

// findProcesses lists the processes whose file below /proc matches.
func findProcesses(name string, match func(string) bool) []int {
	files, _ := filepath.Glob("/proc/[0-9]*/" + name)
	var pids []int
	for _, file := range files {
		body, err := os.ReadFile(file) // #nosec G304 -- process list
		if err != nil || !match(string(body)) {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(filepath.Dir(file))); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// endShims kills the shims that serve this containerd socket.
func endShims(socket string, log io.Writer) error {
	for range 25 {
		pids := findProcesses("cmdline", func(body string) bool { return isShim(body, socket) })
		if len(pids) == 0 {
			return nil
		}
		for _, pid := range pids {
			_, _ = fmt.Fprintf(log, "edgelet-kube: ending the leftover shim %d\n", pid)
			_ = unix.Kill(pid, unix.SIGKILL)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("a container shim does not end")
}

// isShim reports whether a command line is a containerd shim of socket.
func isShim(cmdline, socket string) bool {
	args := strings.Split(cmdline, "\x00")
	if !strings.HasPrefix(filepath.Base(args[0]), "containerd-shim-") {
		return false
	}
	return slices.Contains(args, socket)
}

// removeNamespaces removes network namespaces below dir. When "ip netns add"
// mounted dir over itself while they were there, each one has a second mount
// below that one. Their files stay busy until the mount on top is gone.
func removeNamespaces(dir string, paths []string) error {
	var busy []string
	var failures []error
	for _, path := range paths {
		if err := removeNamespace(path); errors.Is(err, unix.EBUSY) {
			busy = append(busy, path)
		} else {
			failures = append(failures, err)
		}
	}
	if len(busy) == 0 {
		return errors.Join(failures...)
	}
	if err := unmountUnused(dir); err != nil {
		return errors.Join(append(failures, err)...)
	}
	for _, path := range busy {
		failures = append(failures, removeNamespace(path))
	}
	return errors.Join(failures...)
}

// unmountUnused unmounts the top mount at dir. It refuses when something is
// mounted in it, such as a namespace that "ip netns add" made.
func unmountUnused(dir string) error {
	body, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fmt.Errorf("read mounts: %w", err)
	}
	// The last line for a mount point is the one on top. A line starts with
	// the number of the mount and the number of the mount it is in.
	top := ""
	for line := range strings.Lines(string(body)) {
		if fields := strings.Fields(line); len(fields) > 4 && fields[4] == dir {
			top = fields[0]
		}
	}
	for line := range strings.Lines(string(body)) {
		if fields := strings.Fields(line); top != "" && len(fields) > 4 && fields[1] == top {
			return fmt.Errorf("%s is in use, so the network namespaces of the pods can't be removed: delete it with ip netns delete, or restart the host, and try again", fields[4])
		}
	}
	if err := unix.Unmount(dir, unix.UMOUNT_NOFOLLOW); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("unmount %s: %w", dir, err)
	}
	return nil
}

func removeNamespace(path string) error {
	if path == "" {
		return nil
	}
	if err := unix.Unmount(path, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("unmount %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove network namespace: %w", err)
	}
	return nil
}

// unmountBelow unmounts everything at and below dir, the last mount first.
// The kernel lists mounts without symbolic links, so they are resolved first.
func unmountBelow(dir string) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve %s: %w", dir, err)
	}
	dir = resolved
	for range 10 {
		body, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil {
			return fmt.Errorf("read mounts: %w", err)
		}
		points := MountsBelow(string(body), dir)
		if len(points) == 0 {
			return nil
		}
		for _, point := range points {
			if err := unix.Unmount(point, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
				return fmt.Errorf("unmount %s: %w", point, err)
			}
		}
	}
	return fmt.Errorf("mounts below %s keep coming back", dir)
}

// unmountEmpty unmounts what is mounted at dir while dir is empty. The server
// or "ip netns" mounted it, and "ip netns" mounts it again when it needs it.
func unmountEmpty(dir string) {
	for range 10 {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 || unix.Unmount(dir, unix.UMOUNT_NOFOLLOW) != nil {
			return
		}
	}
}

// MountsBelow lists the mount points at and below dir, the newest first.
func MountsBelow(mountinfo, dir string) []string {
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var points []string
	for line := range strings.Lines(mountinfo) {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		point := unescape.Replace(fields[4])
		if point == dir || strings.HasPrefix(point, dir+"/") {
			points = append(points, point)
		}
	}
	slices.Reverse(points)
	return points
}

// removeBridge deletes the pod bridge. A bridge of the same name with another
// address belongs to other software.
func removeBridge(pods *net.IPNet) error {
	link, err := netlink.LinkByName(network.BridgeName)
	var missing netlink.LinkNotFoundError
	if errors.As(err, &missing) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find bridge %s: %w", network.BridgeName, err)
	}
	addresses, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return fmt.Errorf("read addresses of %s: %w", network.BridgeName, err)
	}
	for _, address := range addresses {
		if pods.Contains(address.IP) {
			if err := netlink.LinkDel(link); err != nil {
				return fmt.Errorf("remove bridge %s: %w", network.BridgeName, err)
			}
			return nil
		}
	}
	return nil
}

// removeAddresses removes the address list of our network. No pod is left at
// this point. A list with an address outside the pod network is not ours.
func removeAddresses(root string, pods *net.IPNet) {
	list := filepath.Join(root, "networks", network.Name)
	names, err := os.ReadDir(list)
	if err != nil {
		return
	}
	for _, item := range names {
		if ip := net.ParseIP(item.Name()); ip != nil && !pods.Contains(ip) {
			return
		}
	}
	_ = os.RemoveAll(list)
}

// removeRuntimeState removes what crun and a killed shim keep of a container.
// Other containerd programs use the same directories. The names hold the
// container id, and our socket.
func removeRuntimeState(id, socket string) {
	_ = os.RemoveAll(filepath.Join(sharedState, "runc", podNamespace, id))
	name := sha256.Sum256([]byte(filepath.Join(socket, podNamespace, id)))
	_ = os.Remove(filepath.Join(sharedState, "s", hex.EncodeToString(name[:])))
}

// removeDeadSocket removes a socket file that no process listens on. Kubelet
// leaves one outside its directory.
func removeDeadSocket(ctx context.Context, path string) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err == nil {
		_ = conn.Close()
		return
	}
	if errors.Is(err, unix.ECONNREFUSED) {
		_ = os.Remove(path)
	}
}

// removeEmpty removes the empty directories at and below root, the deepest
// first. The kernel refuses to remove a cgroup that holds a process.
func removeEmpty(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	slices.Reverse(dirs)
	for _, dir := range dirs {
		_ = unix.Rmdir(dir)
	}
}
