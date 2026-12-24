// Package edgelet carries the install scripts, so that the daemon can renew
// the copies on the node.
package edgelet

import _ "embed"

// InstallScript is install.sh of this version.
//
//go:embed install.sh
var InstallScript []byte

// UninstallScript is uninstall.sh of this version.
//
//go:embed uninstall.sh
var UninstallScript []byte
