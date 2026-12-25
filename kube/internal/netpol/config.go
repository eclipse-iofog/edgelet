package netpol

import "io"

// Config is what Run needs to know about the cluster.
type Config struct {
	// Kubeconfig is the admin client file.
	Kubeconfig string
	// Node is the name of this node.
	Node string
	// ServiceCIDR is the service network.
	ServiceCIDR string
	// NodePorts is the NodePort range, for example 30000-32767.
	NodePorts string
	// Log receives one line per finding.
	Log io.Writer
}
