package bundle

import (
	"slices"
	"strings"
	"testing"
)

func TestGlobalArgs(t *testing.T) {
	tests := []struct{ client, global, rest string }{
		{"crictl", "", "ps"},
		{"crictl", "--data-dir /work -D", "exec id server --data-dir /data"},
		{"crictl", "--timeout 10s --data-dir=/work", "exec id server --data-dir=/data"},
		{"crictl", "-r /a.sock -t=10s", "ps -a"},
		{"crictl", "--data-dir /work", ""},
		{"crictl", "--data-dir", ""},
		{"ctr", "-n k8s.io --address /a.sock", "run image id server --address 0.0.0.0"},
		{"kubectl", "exec pod --data-dir /work", "-- server --data-dir /data"},
		{"kubectl", "get pods --data-dir /work", ""},
	}
	for _, tt := range tests {
		global, rest := strings.Fields(tt.global), strings.Fields(tt.rest)
		gotGlobal, gotRest := GlobalArgs(tt.client, slices.Concat(global, rest))
		if !slices.Equal(gotGlobal, global) || !slices.Equal(gotRest, rest) {
			t.Errorf("%s: got %q and %q, want %q and %q", tt.client, gotGlobal, gotRest, global, rest)
		}
	}
}
