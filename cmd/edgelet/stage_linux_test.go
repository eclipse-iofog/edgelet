//go:build linux && !cgo

package main

import (
	"errors"
	"testing"
)

func TestEmbeddedRuntimePath(t *testing.T) {
	const oldRuntime, ownRuntime = "/data/old/bin/edgelet", "/data/own/bin/edgelet"
	tests := []struct {
		name     string
		engine   string
		current  bool // the runtime on disk belongs to this binary
		failure  error
		prepared bool
		want     string
	}{
		{"docker after an upgrade", "docker", false, nil, true, ownRuntime},
		{"podman after an upgrade", "podman", false, nil, true, ownRuntime},
		{"docker at a later start", "docker", true, nil, false, ownRuntime},
		{"edgelet at every start", "edgelet", true, nil, true, ownRuntime},
		{"never the old runtime", "docker", false, errors.New("disk full"), true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, prepared := oldRuntime, false
			if tt.current {
				path = ownRuntime
			}
			got, err := embeddedRuntime{
				isCurrent: func() bool { return tt.current },
				prepare: func() error {
					prepared = true
					if tt.failure == nil {
						path = ownRuntime
					}
					return tt.failure
				},
				binary: func() (string, error) { return path, nil },
			}.path(tt.engine)
			if !errors.Is(err, tt.failure) {
				t.Fatalf("err = %v, want %v", err, tt.failure)
			}
			if got != tt.want || prepared != tt.prepared {
				t.Fatalf("path = %q, prepared = %v; want %q, %v", got, prepared, tt.want, tt.prepared)
			}
		})
	}
}
