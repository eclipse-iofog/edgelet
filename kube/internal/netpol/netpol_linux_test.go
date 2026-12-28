package netpol

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// fakeTools puts programs in PATH that write their name, arguments, and input
// to a file. A program fails when its call contains fail.
func fakeTools(t *testing.T, fail string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	body := "#!/bin/sh\nPATH=/usr/bin:/bin\ncall=\"${0##*/} $*\"\necho \"$call\" >> " + log + "\ncat >> " + log + "\n"
	if fail != "" {
		body += "case $call in *'" + fail + "'*) echo broken >&2; exit 1 ;; esac\n"
	}
	for _, name := range []string{"ipset", "iptables", "iptables-restore", "ip6tables", "ip6tables-restore"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil { // #nosec G306 -- test program
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	return func() string {
		text, err := os.ReadFile(log) // #nosec G304 -- test file
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
}

func TestCheckKernelRemovesItsRules(t *testing.T) {
	calls := fakeTools(t, "")
	if err := checkKernel(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"iptables-restore --wait --noflush\n", "-j NFLOG", "-X " + checkName, "ipset destroy " + checkName + "\n", "ipset destroy " + checkName + "-NET"} {
		if !strings.Contains(calls(), want) {
			t.Errorf("no %q in:\n%s", want, calls())
		}
	}
}

func TestRunNamesWhatIsMissing(t *testing.T) {
	calls := fakeTools(t, "ipset create")
	var log bytes.Buffer
	Run(t.Context(), Config{Log: &log})
	if text := log.String(); !strings.Contains(text, "NO effect") || !strings.Contains(text, "broken") {
		t.Fatalf("log %q", text)
	}
	if strings.Contains(calls(), "iptables-restore") {
		t.Fatalf("rules without a set:\n%s", calls())
	}
}

func TestRunIsQuietAfterStop(t *testing.T) {
	fakeTools(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var log bytes.Buffer
	Run(ctx, Config{Log: &log})
	if log.Len() != 0 {
		t.Fatalf("log %q", log.String())
	}
}

func TestIPv6RulesNameTheBridge(t *testing.T) {
	for _, want := range []string{"-A KUBE-POD-IPV6 -i cni0 -j DROP\n", "-A KUBE-POD-IPV6 -o cni0 -j DROP\n"} {
		if !strings.Contains(ipv6Rules, want) {
			t.Errorf("no %q in:\n%s", want, ipv6Rules)
		}
	}
}

func TestRefuseUntranslated(t *testing.T) {
	calls := fakeTools(t, "-C "+forwardChain)
	if err := refuseUntranslated(t.Context(), "10.43.0.0/16"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"iptables-restore --wait --noflush\n",
		"-A KUBE-POD-SERVICE -i cni0 -d 10.43.0.0/16 -m conntrack --ctstate NEW -j REJECT\n",
		"iptables -w -I KUBE-ROUTER-FORWARD 1 -j KUBE-POD-SERVICE\n",
	} {
		if !strings.Contains(calls(), want) {
			t.Errorf("no %q in:\n%s", want, calls())
		}
	}
}

func TestRefuseUntranslatedAddsOneJump(t *testing.T) {
	calls := fakeTools(t, "")
	if err := refuseUntranslated(t.Context(), "10.43.0.0/16"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(calls(), "-I ") {
		t.Fatalf("second jump:\n%s", calls())
	}
}

func TestCreateForwardChain(t *testing.T) {
	for fail, create := range map[string]bool{"": false, "-S " + forwardChain: true} {
		calls := fakeTools(t, fail)
		if err := createForwardChain(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(calls(), "-N "+forwardChain); got != create {
			t.Errorf("fail %q: created %v:\n%s", fail, got, calls())
		}
	}
}

func TestControllerOptions(t *testing.T) {
	opts := controllerOptions(Config{Node: "n1", ServiceCIDR: "10.43.0.0/16", NodePorts: "30000-32767"})
	if opts.NodePortRange != "30000:32767" || opts.HostnameOverride != "n1" || opts.ClusterIPCIDRs[0] != "10.43.0.0/16" {
		t.Fatalf("%+v", opts)
	}
	if !opts.EnableIPv4 || opts.EnableIPv6 || !opts.RunFirewall || opts.RunRouter || opts.RunServiceProxy {
		t.Fatalf("%+v", opts)
	}
}

func TestHasAddress(t *testing.T) {
	node := &corev1.Node{}
	node.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "n1"}}
	if hasAddress(node) {
		t.Fatal("a hostname is not an address")
	}
	node.Status.Addresses = append(node.Status.Addresses, corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "192.0.2.1"})
	if !hasAddress(node) {
		t.Fatal("no address found")
	}
}
