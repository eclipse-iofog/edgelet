---
title: Deploy applications on Edgelet Kube
description: "Deploy manifests and Helm charts on Edgelet Kube, update without downtime on one server, and see what differs from a larger cluster."
audience: developer
---

# Deploy applications on Edgelet Kube

This page shows how to deploy an application on an Edgelet Kube cluster. It is for developers who use a cluster that someone else runs, and who know Kubernetes basics.

Your usual manifests, charts and `kubectl` commands work. These points differ from a larger cluster:

| Topic | On Edgelet Kube |
| --- | --- |
| Nodes | There is one. If it is down, your application is down. |
| Volumes | They are on the disk of that server. |
| LoadBalancer Services | They get the address of the server. |
| Ingress | Traefik is included, on ports 80 and 443. |
| Updates | The old and the new pod must fit on the same server for a moment. |
| Pod network | IPv4 only |

The operator of the server can turn [add-ons](add-ons.md) off, such as Traefik. Ask them if something is missing on your cluster.

## Connect with kubectl

You need `kubectl` on your computer and a kubeconfig file from the operator, who makes it as described in [Give a user limited rights](access.md#give-a-user-limited-rights). Save it as `~/.kube/config`, or name it for each call:

```bash
kubectl --kubeconfig site-1.yaml get pods
```

Check who you are and what you may do:

```bash
kubectl auth whoami
kubectl auth can-i --list
```

## Deploy a manifest

Save this as `web.yaml`. It runs a small web server in two pods and makes it reachable on port 8088 of the server.

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  replicas: 2
  selector:
    matchLabels: {app: web}
  template:
    metadata:
      labels: {app: web}
    spec:
      containers:
        - name: web
          image: busybox:1.37.0
          command: [sh, -c, "echo hello > /tmp/index.html; exec httpd -f -p 8080 -h /tmp"]
          ports:
            - containerPort: 8080
          lifecycle:
            preStop:
              sleep: {seconds: 5}
          readinessProbe:
            httpGet: {path: /, port: 8080}
          resources:
            requests: {cpu: 50m, memory: 32Mi}
            limits: {memory: 64Mi}
---
apiVersion: v1
kind: Service
metadata:
  name: web
spec:
  type: LoadBalancer
  selector: {app: web}
  ports:
    - port: 8088
      targetPort: 8080
```

Apply it and call it:

```bash
kubectl apply -f web.yaml
kubectl rollout status deployment/web
kubectl get service web
curl http://EXTERNAL_IP:8088/
```

`EXTERNAL_IP` is the address in the column `EXTERNAL-IP` of the third command. The last command prints `hello`.

### Images

The server pulls images from the internet, or from the registries that the operator has set. At a site without internet access, the operator must [add your images](installation.md#install-without-internet-access) first.

Use fixed tags, not `latest`. With `latest`, Kubernetes asks the registry at each start, and the pod does not start while the registry is away.

## Use a Helm chart

The `helm` program works as on any cluster, with your kubeconfig.

An operator can also let the cluster install a chart by itself, with a `HelmChart` object. The cluster installs the chart again after a change of the object, and removes it when the object is deleted.

> **Caution:** The cluster installs the chart with full rights, so only operators may create `HelmChart` objects.

```yaml
apiVersion: helm.cattle.io/v1
kind: HelmChart
metadata:
  name: demo
  namespace: kube-system
spec:
  repo: https://charts.example.com
  chart: demo
  version: 0.1.0
  targetNamespace: shop
  valuesContent: |
    text: hello
```

The installation runs as a job named `helm-install-demo` in `kube-system`. If the chart doesn't appear, look at the log of that job.

## Write workloads for one server

Set requests for every container, and a memory limit. A pod only starts if the requests of all pods together fit on the server. The memory limit protects the other applications from yours.

Two pods help during an update, or when one program crashes. They don't help when the server fails, because both are on it.

### Update without downtime

With the default strategy, Kubernetes starts a new pod before it stops an old one. On one server, this needs the following:

- There is room for one more pod. Otherwise the new pod stays `Pending` and the update waits, while the old version keeps running.
- The pod does not use a host port. Two pods can't have the same one.
- The container has a readiness probe, so that only ready pods get traffic.
- The old pod waits a moment before it stops. The `preStop` sleep in `web.yaml` does this. Without it, some requests can fail during an update.

If you can't meet one of the first two points, use the strategy `Recreate`. The old pods then stop first, and the application is away for a short time.

To go back to the version before:

```bash
kubectl rollout undo deployment/web
```

### What has no effect

Edgelet Kube places pods by requests, node selector, node affinity, taints and host ports. It has no Kubernetes scheduler, so these settings behave differently:

| Setting | What happens |
| --- | --- |
| Pod affinity and anti-affinity | Ignored |
| Topology spread | Ignored |
| Priority | A pod with a higher priority does not push out another one when it starts. |
| Another `schedulerName` | The pod waits for that scheduler, and does not start without it. |

Charts that need three nodes often use anti-affinity. They start here, but all their pods are on the same server.

### When the server restarts

Pods of a Deployment, StatefulSet or DaemonSet start again by themselves, in no fixed order. Write your application so that it waits for a database that is not there yet.

An upgrade of Edgelet Kube does not stop your pods. See [What keeps running](architecture.md#what-keeps-running).

## Choose a container runtime

Pods run with crun, and you don't need to set anything. For WebAssembly or a GPU, the server needs another runtime. If the operator has installed one, the cluster has a RuntimeClass for it:

```bash
kubectl get runtimeclass
```

A user with rights in only one namespace gets `Forbidden` here. In that case, ask the operator for the name. Then name the class in the pod:

```yaml
spec:
  runtimeClassName: wasmtime
  containers:
    - name: app
      image: registry.example.com/app-wasm:1.0
```

| Kind | Names the server knows |
| --- | --- |
| Linux containers | `crun` (default), `runc` |
| NVIDIA GPU | `nvidia`, `nvidia-cdi`, `nvidia-experimental` |
| WebAssembly | `edgelet-wasmtime`, `wasmtime`, `wasmedge`, `wasmer`, `wws`, `spin`, `slight`, `lunatic` |

Only `crun` is included. A class exists only if its runtime was on the server at the last start of Edgelet Kube. A pod that names another one is refused with `RuntimeClass "wasmtime" not found`.
