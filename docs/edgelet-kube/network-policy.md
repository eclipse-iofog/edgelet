---
title: Edgelet Kube network policies
description: "How Edgelet Kube enforces NetworkPolicy objects, an example, what the kernel needs, and the limits to know about."
audience: operator
---

# Edgelet Kube network policies

This page describes how Edgelet Kube enforces `NetworkPolicy` objects and where the limits are. It is for operators, and for developers who write policies.

The server enforces the policies by default. The rules are in the kernel (iptables and ipset), so they stay active while the server is stopped or upgraded.

## Example

By default, each pod can reach every other pod. This policy lets only pods with the label `app: web` reach the database on port 5432:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: db-only-from-web
spec:
  podSelector:
    matchLabels:
      app: db
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector:
            matchLabels:
              app: web
      ports:
        - port: 5432
```

A policy also applies to devices outside the host. To let them in, see [Limit who can connect](expose-applications.md#limit-who-can-connect).

If you limit outgoing traffic, also allow DNS: port 53 to the pods of `kube-system`, over UDP and TCP.

## Limits

- A pod that just started can open connections for a short time, until its address is known.
- A connection that is already open stays open when a policy changes.
- The node itself always reaches its pods, for example for health checks.
- IPv6 traffic from and to pods is dropped, because it would pass around the policies.
- Without ipset support in the kernel, policies have no effect. Pods still run. The installer warns, and the server logs an error at the start.

The [kernel settings](installation.md#kernel-settings) list the modules that policies need.

## Turn policies off

Set `disable-network-policy: true` and restart the service. The restart removes the rules. IPv6 traffic from and to pods is then no longer dropped.
