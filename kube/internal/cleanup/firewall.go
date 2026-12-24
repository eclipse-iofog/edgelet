package cleanup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/containernetworking/plugins/pkg/utils"

	"github.com/eclipse-iofog/edgelet-kube/internal/network"
)

// kubeChain starts the name of every chain kubelet and kube-proxy create.
const kubeChain = "KUBE-"

// firewallTimeout limits one firewall command. Another program can hold the
// lock.
const firewallTimeout = 30 * time.Second

// podChain starts the name of the chains the network plugins create per pod.
// Every program that uses these plugins has chains with this name.
const podChain = "CNI-"

// podChains are the names of the chains that the network plugins create for
// these sandboxes. An interrupted teardown leaves such a chain without a rule.
func podChains(tasks []Task) []string {
	names := make([]string, 0, len(tasks))
	for _, item := range tasks {
		names = append(names, utils.FormatChainName(network.Name, item.id))
	}
	return names
}

// removeFirewall removes the KUBE- chains, the chains of our pods, and the
// rules that lead to them. known are chains of our pods.
func removeFirewall(ctx context.Context, pods *net.IPNet, known []string) error {
	var failures []error
	for _, tool := range []string{"iptables", "ip6tables"} {
		if err := cleanTables(ctx, tool, pods, known); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", tool, err))
		}
	}
	return errors.Join(failures...)
}

func cleanTables(ctx context.Context, tool string, pods *net.IPNet, known []string) error {
	ctx, cancel := context.WithTimeout(ctx, firewallTimeout)
	defer cancel()
	saved, err := exec.CommandContext(ctx, tool+"-save").Output() // #nosec G204 -- fixed names
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("list rules: %w", err)
	}
	changes := removal(string(saved), pods, known)
	if changes == "" {
		return nil
	}
	restore := exec.CommandContext(ctx, tool+"-restore", "--noflush") // #nosec G204 -- fixed names
	restore.Stdin = strings.NewReader(changes)
	var out bytes.Buffer
	restore.Stdout, restore.Stderr = &out, &out
	if err := restore.Run(); err != nil {
		return fmt.Errorf("remove rules: %w: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}

// removal is the iptables-restore input that removes our chains from a saved
// rule set. It names only these chains and the rules that jump to them, so a
// rule another program adds in the meantime stays.
func removal(saved string, pods *net.IPNet, known []string) string {
	var out strings.Builder
	var table string
	var chains, rules []string
	for line := range strings.Lines(saved) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "*"):
			table, chains, rules = line, nil, nil
		case strings.HasPrefix(line, ":"):
			name, _, _ := strings.Cut(line[1:], " ")
			chains = append(chains, name)
		case strings.HasPrefix(line, "-A "):
			rules = append(rules, line)
		case line == "COMMIT":
			removeChains(&out, table, chains, rules, pods, known)
		}
	}
	return out.String()
}

func removeChains(out *strings.Builder, table string, chains, rules []string, pods *net.IPNet, known []string) {
	ours := map[string]bool{}
	for _, name := range chains {
		ours[name] = strings.HasPrefix(name, kubeChain) || slices.Contains(known, name)
	}
	for _, rule := range rules {
		if name := strings.Fields(rule)[1]; strings.HasPrefix(name, podChain) && namesPod(rule, pods) {
			ours[name] = true
		}
	}
	chains = slices.DeleteFunc(chains, func(name string) bool { return !ours[name] })
	if len(chains) == 0 {
		return
	}
	_, _ = fmt.Fprintln(out, table)
	// Naming a chain empties it. Chains refer to each other, so all are
	// emptied before the first is deleted.
	for _, name := range chains {
		_, _ = fmt.Fprintf(out, ":%s - [0:0]\n", name)
	}
	for _, rule := range rules {
		if !ours[strings.Fields(rule)[1]] && ours[jump(rule)] {
			_, _ = fmt.Fprintln(out, "-D "+strings.TrimPrefix(rule, "-A "))
		}
	}
	for _, name := range chains {
		_, _ = fmt.Fprintf(out, "-X %s\n", name)
	}
	_, _ = fmt.Fprintln(out, "COMMIT")
}

// jump is the chain a rule leads to.
func jump(rule string) string {
	fields := strings.Fields(rule)
	for i, field := range fields[:len(fields)-1] {
		if field == "-j" || field == "-g" {
			return fields[i+1]
		}
	}
	return ""
}

// namesPod reports whether a rule has an address or a network inside pods.
func namesPod(rule string, pods *net.IPNet) bool {
	for _, field := range strings.Fields(rule) {
		address, _, _ := strings.Cut(field, "/")
		if host, _, err := net.SplitHostPort(address); err == nil {
			address = host
		}
		if ip := net.ParseIP(address); ip != nil && pods.Contains(ip) {
			return true
		}
	}
	return false
}
