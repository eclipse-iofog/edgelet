//go:build linux && !cgo

package cmd

import (
	"fmt"
	"strings"

	"github.com/eclipse-iofog/edgelet/pkg/data"
)

func formatVerboseVersionDetails() string {
	var b strings.Builder
	if hash := data.EmbeddedBundleHash(); hash != "" {
		_, _ = fmt.Fprintf(&b, "  embed hash: %s\n", hash)
	}
	if path, err := data.RuntimeBinary(); err == nil {
		_, _ = fmt.Fprintf(&b, "  fat runtime: %s\n", path)
	} else {
		_, _ = b.WriteString("  fat runtime: (not extracted)\n")
	}
	// The installer reads this line to decide whether an upgrade or rollback must drain first.
	_, _ = b.WriteString("  workload handover: yes\n")
	return b.String()
}
