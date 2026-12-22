//go:build !linux

package cgroup

import "errors"

func kindOf(string) (mountKind, error) {
	return mountNone, errors.New("cgroups need Linux")
}
