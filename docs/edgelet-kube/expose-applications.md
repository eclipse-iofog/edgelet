---
title: Expose applications on Edgelet Kube
description: "Choose between a Service, an Ingress and port forwarding on Edgelet Kube, get a certificate, and limit who can connect to your pods."
audience: developer
---

# Expose applications on Edgelet Kube

This page shows how to make an application reachable and how to limit who can connect. It is for developers. The examples use the `web` application from [Deploy a manifest](deploy-applications.md#deploy-a-manifest), in the namespace `shop`.

## Choose a way

Choose by who needs to reach the application:

| Who | Use | Address |
| --- | --- | --- |
| Other pods | Service of type `ClusterIP` | `http://web.shop:8088` |
| Devices at the site, any protocol | Service of type `LoadBalancer` | Server address, port of the Service |
| Devices at the site, if a high port is fine | Service of type `NodePort` | Server address, port 30000 to 32767 |
| Browsers, by host name | Ingress | Server address, ports 80 and 443 |
| Only you, for a test | `kubectl port-forward deployment/web 18080:8080` | `http://127.0.0.1:18080` |

All LoadBalancer Services share the one address of the server, and each port can be used only once. A second Service with the same port gets no error message. Check with `kubectl get services -A`, or ask the operator. Ports 80 and 443 belong to Traefik.

On the server itself, use the address of the server too. LoadBalancer Services and Ingress don't answer on `127.0.0.1` or `localhost`.

## Add an Ingress with a certificate

Point the host name to the server in your DNS. Then apply this Ingress with your host name instead of `web.example.com`:

```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  annotations:
    cert-manager.io/cluster-issuer: selfsigned
spec:
  ingressClassName: traefik
  tls:
    - hosts: [web.example.com]
      secretName: web-tls
  rules:
    - host: web.example.com
      http:
        paths:
          - path: /
            pathType: Prefix
            backend:
              service:
                name: web
                port:
                  number: 8088
```

| Issuer | When to use it |
| --- | --- |
| `selfsigned` | There whenever cert-manager is on. Browsers show a warning. |
| `letsencrypt-prod` | Only if the operator has set an email address for it. The server must be reachable from the internet on port 80 under this name. |

Without the `tls` lines and the annotation, the application is reachable over plain HTTP.

## Limit who can connect

By default, each pod can reach every other pod. A `NetworkPolicy` limits this. Here, only pods with the label `app: store` reach the web pods:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: web-from-store
spec:
  podSelector:
    matchLabels: {app: web}
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector:
            matchLabels: {app: store}
```

Everyone else then gets `Connection refused`, also the devices at the site that use the LoadBalancer Service. To let them in, add their network to the `from` list:

```yaml
        - ipBlock:
            cidr: 192.168.1.0/24
```

The server itself can always reach your pods. See [Edgelet Kube network policies](network-policy.md) for the other limits and for outgoing traffic.
