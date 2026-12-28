---
title: Edgelet Kube networking
description: "The pod and Service networks of Edgelet Kube, the ways to reach a workload from outside the host, and what a host firewall must allow."
audience: operator
---

# Edgelet Kube networking

This page describes the networks of an Edgelet Kube node and what to open in a firewall. It is for operators.

## Pod and Service networks

Pods get addresses from `10.42.0.0/24`, and Services from `10.43.0.0/16`. If your site already uses these networks, set `cluster-cidr` and `service-cidr` before the first start. See [Edgelet Kube configuration](configuration.md#network).

The pod network is IPv4 only.

## Reach a workload from outside

| Way | Address |
| --- | --- |
| NodePort Service | Any address of the host, on a port between 30000 and 32767 |
| LoadBalancer Service | The node address, on the port of the Service. Two Services can't use the same port. |
| Ingress through Traefik | The node address, on ports 80 and 443 |

LoadBalancer Services and Ingress don't answer on `127.0.0.1` of the host. Use the node address there too.

[Expose applications on Edgelet Kube](expose-applications.md) has examples for each way.

## Host firewall

If the host has a firewall, allow this traffic:

- The ports that you use from outside, such as 6443 for `kubectl`, and 80 and 443 for Ingress
- All traffic from and to the pod and Service networks

The project does not test Edgelet Kube with firewalld and ufw.
