# test/edgelet-kube/lifecycle/lib/guest.sh — helpers that run on the node.
# shellcheck shell=sh
#
# POSIX sh and BusyBox only, no extra packages. node_run puts this file in front of every
# script that it sends.

STAGE=/var/tmp/edgelet-kube-lifecycle
STATE="${STAGE}/state"
PROGRAM=/usr/local/bin/edgelet-kube
DATA_DIR=/var/lib/edgelet-kube
CONFIG_DIR=/etc/edgelet-kube
# shellcheck disable=SC2034 # node.sh uses it
BOOT_ID=/proc/sys/kernel/random/boot_id

k() { "${PROGRAM}" kubectl --kubeconfig "${CONFIG_DIR}/edgelet-kube.yaml" "$@"; }

# service start|stop|restart
service() {
    if [ -d /run/systemd/system ]; then
        systemctl "$1" edgelet-kube
    else
        rc-service edgelet-kube "$1"
    fi
}

service_files() {
    ls /etc/systemd/system/edgelet-kube.service /etc/init.d/edgelet-kube 2>/dev/null
}

server_log() {
    if [ -d /run/systemd/system ]; then
        journalctl -u edgelet-kube --no-pager -n "$1"
    else
        tail -n "$1" /var/log/edgelet-kube.log
    fi
}

server_pid() { pgrep -f "^${PROGRAM} [s]erver" | head -n1; }

containerd_pids() { pgrep -f -- '[-]-edgelet-kube-containerd-child'; }

containerd_pid() { containerd_pids | head -n1; }

# wait_for SECONDS COMMAND...
wait_for() {
    _end=$(( $(date +%s) + $1 ))
    shift
    until "$@"; do
        [ "$(date +%s)" -lt "${_end}" ] || return 1
        sleep 1
    done
}

server_gone() { [ -z "$(server_pid)" ]; }

# new_containerd OLD_PID, new_server OLD_PID — another process took over.
new_containerd() {
    _pid=$(containerd_pid)
    [ -n "${_pid}" ] && [ "${_pid}" != "$1" ] && "${PROGRAM}" ctr version >/dev/null 2>&1
}
new_server() {
    _pid=$(server_pid)
    [ -n "${_pid}" ] && [ "${_pid}" != "$1" ]
}

# workload_processes prints one line per workload: its name, PID and start time.
workload_processes() {
    for _name in life-a life-b; do
        for _pid in $(pgrep -f "[/]state/${_name}"); do
            _start=$(awk '{ print $22 }' "/proc/${_pid}/stat" 2>/dev/null) || continue
            echo "${_name} ${_pid} ${_start}"
        done
    done
}

process_of() { workload_processes | awk -v name="$1" '$1 == name { print $2; exit }'; }

runs_once() { [ "$(workload_processes | awk '{ print $1 }' | xargs)" = "life-a life-b" ]; }

# answers POD — the pod runs and kubelet can run a command in it.
answers() { [ "$(k exec "$1" -- echo yes 2>/dev/null)" = yes ]; }

# node_works — API server, kubelet, containerd and both pods.
node_works() { runs_once && answers life-a && answers life-b; }

# starts NAME, stops NAME — how often the workload started, and ended after SIGTERM.
starts() { grep -c '^start$' "${STATE}/$1" 2>/dev/null || true; }
stops() { grep -c '^term$' "${STATE}/$1" 2>/dev/null || true; }

# counts prints "starts/stops" of both workloads.
counts() { echo "$(starts life-a)/$(stops life-a) $(starts life-b)/$(stops life-b)"; }

counts_are() { [ "$(counts)" = "$1" ]; }

# pod_manifest NAME — a pod that writes "start", serves "ok" on port 8080, and writes "term"
# when it gets SIGTERM.
pod_manifest() {
    cat <<YAML
apiVersion: v1
kind: Pod
metadata:
  name: $1
  labels:
    app: $1
spec:
  terminationGracePeriodSeconds: 20
  containers:
  - name: main
    image: docker.io/library/alpine:3.19
    imagePullPolicy: IfNotPresent
    command:
    - /bin/sh
    - -c
    - "trap 'echo term >> /state/$1; exit 0' TERM; echo start >> /state/$1; nc -lk -p 8080 -e echo ok & while :; do sleep 1; done"
    volumeMounts:
    - name: state
      mountPath: /state
  volumes:
  - name: state
    hostPath:
      path: ${STATE}
YAML
}

# mark NAME — an object that shows which state of the cluster is there.
mark() { k create configmap "$1" --from-literal=set=yes; }
marked() { k get configmap "$1" >/dev/null 2>&1; }

# apply_policy — only pods with the label access=yes reach life-a.
apply_policy() {
    k apply -f - <<YAML
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: life-a
spec:
  podSelector:
    matchLabels:
      app: life-a
  policyTypes: [Ingress]
  ingress:
  - from:
    - podSelector:
        matchLabels:
          access: "yes"
YAML
}

pod_ip() { k get pod "$1" -o jsonpath='{.status.podIP}'; }

# connects IP — life-b reaches the port of life-a. It enters the pod from the host, so it also
# works while the server is stopped.
connects() {
    [ "$(nsenter -t "$(process_of life-b)" -m -n /usr/bin/nc -w 3 "$1" 8080 </dev/null 2>/dev/null)" = ok ]
}
blocked() { ! connects "$1"; }

# refused IP — a call from life-b ends with an error at once. "timeout" ends a call without an answer
# with another exit code.
refused() {
    _status=0
    _pid=$(process_of life-b)
    [ -n "${_pid}" ] || return 1
    timeout 2 nsenter -t "${_pid}" -m -n /usr/bin/nc -w 10 "$1" 8080 </dev/null >/dev/null 2>&1 || _status=$?
    [ "${_status}" -eq 1 ]
}

# reused_address — a pod that gets the address of a pod before it is reached at once, from the host
# and from life-b. "refused" and "ok" both show that the pod answers.
reused_address() {
    _pid=$(process_of life-b)
    [ -n "${_pid}" ] || return 1
    _last=/var/lib/cni/networks/bridge/last_reserved_ip.0
    _before=$(cat "${_last}")
    _ip=
    for _n in 1 2 3; do
        echo "${_before}" | tr -d '\n' > "${_last}"
        pod_manifest life-c | k apply -f - && k wait pod/life-c --for=condition=Ready --timeout=60s || return 1
        [ -z "${_ip}" ] || [ "$(pod_ip life-c)" = "${_ip}" ] || { echo 'life-c got another address'; return 1; }
        _ip=$(pod_ip life-c)
        for _namespaces in "-m" "-m -n"; do
            _status=0
            # shellcheck disable=SC2086 # the options are words
            timeout 3 nsenter -t "${_pid}" ${_namespaces} /usr/bin/nc -w 10 "${_ip}" 8080 </dev/null >/dev/null 2>&1 || _status=$?
            [ "${_status}" -le 1 ] || { echo "no answer from pod ${_n} at ${_ip} (nsenter ${_namespaces})"; return 1; }
        done
        k delete pod life-c --now
    done
}

container_namespaces() {
    for _ns in /run/netns/cni-*; do
        [ ! -e "${_ns}" ] || basename "${_ns}"
    done
}

# iptables_rules prints the rules with a copy of the bundled iptables, which stays after an uninstall.
iptables_rules() { "${STAGE}/xtables-nft-multi" iptables-save; }
keep_iptables() {
    cp "$(find "${DATA_DIR}/data" -path '*/bin/aux/xtables-nft-multi' | head -n1)" "${STAGE}/"
}

# leftovers prints what an uninstall should have removed.
leftovers() {
    pgrep -f '[e]dgelet-kube' | while read -r _pid; do
        # The path of the staging directory has the name too.
        tr '\0' ' ' < "/proc/${_pid}/cmdline" 2>/dev/null | grep -v "${STAGE}" | sed 's/^/process: /'
    done
    workload_processes | sed 's/^/process: /'
    service_files | sed 's/^/service: /'
    container_namespaces | sed 's/^/network namespace: /'
    [ ! -e /sys/class/net/cni0 ] || echo "bridge: cni0"
    grep -E ' (/var/lib|/run)/(edgelet-kube|kubelet)' /proc/mounts | awk '{ print "mount: " $2 }'
    ls -d /run/edgelet-kube "${PROGRAM}" /usr/local/bin/edgelet-kube-uninstall.sh 2>/dev/null | sed 's/^/file: /'
    iptables_rules | grep -E '^:(KUBE|CNI)-' | sed 's/^/firewall chain: /'
}
