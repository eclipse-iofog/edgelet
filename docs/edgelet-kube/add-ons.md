---
title: Edgelet Kube add-ons
description: "The add-ons included in Edgelet Kube, such as DNS, volumes, Ingress and certificates, and how to leave out the ones you don't need."
audience: operator
---

# Edgelet Kube add-ons

This page lists the add-ons that Edgelet Kube installs in the cluster, and shows how to leave one out. It is for operators.

## Included add-ons

All add-ons are on by default.

| Name | What it does |
| --- | --- |
| `coredns` | DNS for Services and pods |
| `local-storage` | Volumes on the disk of the host, with the storage class `local-path` |
| `servicelb` | Gives Services of type `LoadBalancer` the node address |
| `traefik` | Ingress on ports 80 and 443 |
| `cert-manager` | Certificates |
| `metrics-server` | `kubectl top` and autoscaling |
| `gateway-api-crd` | The Gateway API resource types only. Traefik serves Ingress, not Gateway. |
| `runtimes` | One RuntimeClass for each container runtime on the host. `crun` is always there. |

On riscv64, `metrics-server` and `cert-manager` are not included.

The versions of the charts and images are in [kube/SBOM.md](../../kube/SBOM.md).

## Leave an add-on out

Name the add-ons you don't need in `/etc/edgelet-kube/config.yaml`, and restart the service:

```yaml
disable:
  - traefik
  - cert-manager
```

A disabled add-on is also removed from a running cluster at the next start.

`disable-helm-controller: true` turns off the Helm controller. Edgelet Kube then does not install Traefik, cert-manager and the Gateway API types. If they are already in the cluster, they stay.

## Certificate issuers

cert-manager comes with the issuer `selfsigned`. You also get `letsencrypt-prod` if you set `cluster-issuer-email` and leave Traefik and cert-manager on. The host must then be reachable from the internet on port 80.

To use an issuer, see [Add an Ingress with a certificate](expose-applications.md#add-an-ingress-with-a-certificate).
