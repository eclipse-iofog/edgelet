package netpol

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/eclipse-iofog/edgelet-kube/internal/network"
)

const (
	// ipv6Chain drops all IPv6 traffic of the pods. The cleanup command
	// removes every chain with a name that starts with KUBE-.
	ipv6Chain = "KUBE-POD-IPV6"
	// serviceChain refuses calls of the pods to a Service address that
	// kube-proxy did not translate.
	serviceChain = "KUBE-POD-SERVICE"
	// forwardChain is the chain of the controller for forwarded packets. The
	// controller keeps it at the top of FORWARD. When it
	// rewrites its rules, a rule of another program that was there before stays
	// in place, before the final ACCEPT.
	forwardChain = "KUBE-ROUTER-FORWARD"
	// checkName starts the names of the chain and the sets of checkKernel.
	checkName = "KUBE-NWPLCY-CHECK"
	// commandTimeout limits one firewall command. Another program can hold
	// the lock.
	commandTimeout = 30 * time.Second

	ipv6Dir        = "/proc/sys/net/ipv6"
	bridgeCallIPv6 = "/proc/sys/net/bridge/bridge-nf-call-ip6tables"
)

// ipv6Rules drops what comes from a pod or goes to one through the bridge.
// Traffic between two pods passes FORWARD, traffic to this host INPUT.
var ipv6Rules = fmt.Sprintf(`*filter
:%[1]s - [0:0]
-A %[1]s -i %[2]s -j DROP
-A %[1]s -o %[2]s -j DROP
COMMIT
`, ipv6Chain, network.BridgeName)

// checkRules has one rule for every kernel feature that the controller uses.
var checkRules = fmt.Sprintf(`*filter
:%[1]s - [0:0]
-A %[1]s -m comment --comment check -m set --match-set %[1]s src -j RETURN
-A %[1]s -m addrtype --src-type LOCAL -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A %[1]s -p tcp -m multiport --dports 80,443 -j MARK --set-xmark 0x10000/0x10000
-A %[1]s -m physdev --physdev-is-bridged -j RETURN
-A %[1]s -m mark ! --mark 0x10000/0x10000 -m limit --limit 10/minute --limit-burst 10 -j NFLOG --nflog-group 100
-A %[1]s -m mark ! --mark 0x10000/0x10000 -j REJECT
COMMIT
`, checkName)

// checkKernel reports what the controller needs and this host does not have.
// The controller ends the whole process when a rule fails, so this runs first.
// Nothing leads to the chain it creates, and the chain and the sets are removed
// at the end.
func checkKernel(ctx context.Context) error {
	sets := map[string]string{checkName: "hash:ip", checkName + "-NET": "hash:net"}
	defer func() {
		for name := range sets {
			_ = run(context.WithoutCancel(ctx), "", "ipset", "destroy", name)
		}
	}()
	for name, kind := range sets {
		if err := run(ctx, "", "ipset", "create", name, kind, "timeout", "0", "-exist"); err != nil {
			return err
		}
	}
	if err := run(ctx, checkRules, "iptables-restore", "--wait", "--noflush"); err != nil {
		return err
	}
	return run(ctx, "*filter\n:"+checkName+" - [0:0]\n-X "+checkName+"\nCOMMIT\n", "iptables-restore", "--wait", "--noflush")
}

// serviceRules refuses a new connection from a pod that still has a Service
// address when it is forwarded. kube-proxy has translated the address by then if
// the Service has a ready pod.
func serviceRules(serviceCIDR string) string {
	return fmt.Sprintf(`*filter
:%[1]s - [0:0]
-A %[1]s -i %[2]s -d %[3]s -m conntrack --ctstate NEW -j REJECT
COMMIT
`, serviceChain, network.BridgeName, serviceCIDR)
}

// createForwardChain creates the chain of the controller if it is missing. Call
// it before the controller runs: the controller ends the whole process when it
// cannot create a chain that has appeared meanwhile.
func createForwardChain(ctx context.Context) error {
	if run(ctx, "", "iptables", "-w", "-S", forwardChain) == nil {
		return nil
	}
	return run(ctx, "", "iptables", "-w", "-N", forwardChain)
}

// refuseUntranslated refuses calls of the pods to a Service without a ready pod.
// The controller accepts the packets of a pod before the REJECT rules of
// kube-proxy see them. The kernel would then remember the connection without a
// translation, and it would hang even after the Service is ready.
func refuseUntranslated(ctx context.Context, serviceCIDR string) error {
	if err := run(ctx, serviceRules(serviceCIDR), "iptables-restore", "--wait", "--noflush"); err != nil {
		return err
	}
	if run(ctx, "", "iptables", "-w", "-C", forwardChain, "-j", serviceChain) == nil {
		return nil
	}
	return run(ctx, "", "iptables", "-w", "-I", forwardChain, "1", "-j", serviceChain)
}

// BlockIPv6 drops all IPv6 traffic of the pods. A host without IPv6 needs no
// rules.
func BlockIPv6(ctx context.Context) error {
	if _, err := os.Stat(ipv6Dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := run(ctx, ipv6Rules, "ip6tables-restore", "--wait", "--noflush"); err != nil {
		return err
	}
	for _, chain := range []string{"INPUT", "FORWARD"} {
		if run(ctx, "", "ip6tables", "-w", "-C", chain, "-j", ipv6Chain) == nil {
			continue
		}
		if err := run(ctx, "", "ip6tables", "-w", "-I", chain, "1", "-j", ipv6Chain); err != nil {
			return err
		}
	}
	// Without this setting, traffic between two pods passes no rule.
	body, err := os.ReadFile(bridgeCallIPv6)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(body)) != "1" {
		return errors.New("the sysctl net.bridge.bridge-nf-call-ip6tables is not 1")
	}
	return nil
}

func run(ctx context.Context, input, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- fixed names, from the PATH of the server
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", strings.Join(cmd.Args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
