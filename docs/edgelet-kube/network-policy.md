---
title: edgelet-kube network policies
description: "How edgelet-kube enforces NetworkPolicy objects, what the kernel needs, and the limits to know about."
audience: operator
---

# edgelet-kube network policies

This page describes how edgelet-kube enforces `NetworkPolicy` objects and where the limits are.

The server enforces `NetworkPolicy` objects. The rules are in the kernel (iptables and ipset), so they stay active while the server is stopped or upgraded. `disable-network-policy: true` turns this off, and the next start removes the rules.

- A new pod can open connections for a short time, until its address is known. A connection that is already open stays open when a policy changes.
- The node itself always reaches its pods, for example for health checks.
- The pod network is IPv4 only. IPv6 traffic from and to pods is dropped, because it would pass around the policies. For this, the server sets the sysctl `net.bridge.bridge-nf-call-ip6tables` on hosts with IPv6. With `protect-kernel-defaults`, set it yourself.
- If the kernel has no ipset support, pods run, but policies have no effect. The server logs an error at the start, and the installer warns.
