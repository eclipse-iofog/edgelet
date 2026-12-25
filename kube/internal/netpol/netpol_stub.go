//go:build !linux

package netpol

import "context"

// Run does nothing. The server runs on Linux only.
func Run(context.Context, Config) {}
