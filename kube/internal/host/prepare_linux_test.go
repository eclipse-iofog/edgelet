package host

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSysctl(t *testing.T, sys, name, value string) {
	t.Helper()
	path := filepath.Join(sys, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareKernelLoadsModuleAndSetsValues(t *testing.T) {
	sys := t.TempDir()
	writeSysctl(t, sys, ipForward, "0\n")
	loads := 0
	load := func(context.Context, string) error {
		loads++
		writeSysctl(t, sys, bridgeCall, "0\n")
		return nil
	}
	var log bytes.Buffer
	if err := prepareKernel(t.Context(), sys, Config{Log: &log}, load); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ipForward, bridgeCall} {
		body, err := os.ReadFile(filepath.Join(sys, name))
		if err != nil || string(body) != "1\n" {
			t.Fatalf("%s is %q, %v", name, body, err)
		}
	}
	if !strings.Contains(log.String(), "net.ipv4.ip_forward=1") {
		t.Fatalf("log %q", log.String())
	}
	log.Reset()
	if err := prepareKernel(t.Context(), sys, Config{Log: &log}, load); err != nil {
		t.Fatal(err)
	}
	if loads != 1 || log.Len() != 0 {
		t.Fatalf("second run: %d loads, log %q", loads, log.String())
	}
}

func TestPrepareKernelFiltersIPv6(t *testing.T) {
	for name, test := range map[string]struct {
		filter, hasIPv6 bool
		want            string
	}{
		"on":                {filter: true, hasIPv6: true, want: "1\n"},
		"off":               {hasIPv6: true, want: "0\n"},
		"host without IPv6": {filter: true, want: "0\n"},
	} {
		t.Run(name, func(t *testing.T) {
			sys := t.TempDir()
			for _, key := range []string{ipForward, bridgeCall, bridgeCallIPv6} {
				writeSysctl(t, sys, key, "0\n")
			}
			if test.hasIPv6 {
				writeSysctl(t, sys, ipv6+"/conf/all/forwarding", "0\n")
			}
			if err := prepareKernel(t.Context(), sys, Config{FilterIPv6: test.filter, Log: &bytes.Buffer{}}, nil); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(sys, bridgeCallIPv6))
			if err != nil || string(body) != test.want {
				t.Fatalf("%s is %q, %v", bridgeCallIPv6, body, err)
			}
		})
	}
}

func TestPrepareKernelNamesModule(t *testing.T) {
	sys := t.TempDir()
	writeSysctl(t, sys, ipForward, "0\n")
	cause := errors.New("no such module")
	err := prepareKernel(t.Context(), sys, Config{Log: &bytes.Buffer{}}, func(context.Context, string) error { return cause })
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), bridgeModule) {
		t.Fatalf("error %v", err)
	}
}

func TestModprobeUsesBundledOne(t *testing.T) {
	good, bad := t.TempDir(), t.TempDir()
	mark := filepath.Join(good, "called")
	for dir, body := range map[string]string{good: "echo \"$1\" > " + mark, bad: "exit 1"} {
		if err := os.WriteFile(filepath.Join(dir, "modprobe"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { // #nosec G306 -- test program
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bad)
	if err := modprobe(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/sbin/modprobe"); err == nil {
		t.Skip("this host has its own modprobe")
	}
	body, err := os.ReadFile(mark) // #nosec G304 -- test file
	if err != nil || strings.TrimSpace(string(body)) != bridgeModule {
		t.Fatalf("bundled modprobe got %q, %v", body, err)
	}
}

func TestRootShared(t *testing.T) {
	const private = "22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n"
	const shared = "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n"
	const other = "23 22 0:5 / /dev rw shared:2 - devtmpfs dev rw\n"
	for name, test := range map[string]struct {
		info string
		want bool
	}{
		"private":        {private + other, false},
		"shared":         {shared + other, true},
		"private on top": {shared + private, false},
		"slave":          {"22 1 8:1 / / rw master:1 - ext4 shared:x rw\n", false},
	} {
		if got := rootShared(test.info); got != test.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
