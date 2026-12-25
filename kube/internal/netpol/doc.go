// Package netpol enforces NetworkPolicy objects on this node.
//
// The kube-router library translates the policies into iptables rules and
// ipsets. The kernel keeps them while the server is stopped, so running pods
// stay protected through a restart or an upgrade.
//
// The pod network is IPv4 only, but the kernel gives every pod an IPv6
// link-local address. BlockIPv6 closes that way around the policies.
package netpol
