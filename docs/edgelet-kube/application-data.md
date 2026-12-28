---
title: Keep application data on Edgelet Kube
description: "Keep application data in volumes on Edgelet Kube, know when it is deleted, and pass settings and passwords with ConfigMaps and Secrets."
audience: developer
---

# Keep application data on Edgelet Kube

This page shows how to keep data in volumes, and settings in ConfigMaps and Secrets. It is for developers who deploy applications on Edgelet Kube.

## Keep data in a volume

Files in a container are lost when the pod is replaced. Put data that must stay in a volume:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data
spec:
  accessModes: [ReadWriteOnce]
  resources:
    requests:
      storage: 5Gi
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: store
spec:
  strategy:
    type: Recreate
  selector:
    matchLabels: {app: store}
  template:
    metadata:
      labels: {app: store}
    spec:
      containers:
        - name: store
          image: busybox:1.37.0
          command: [sh, -c, "date >> /data/starts; exec sleep infinity"]
          volumeMounts:
            - name: data
              mountPath: /data
      volumes:
        - name: data
          persistentVolumeClaim:
            claimName: data
```

> **Warning:** If you delete the claim, the data is deleted as soon as no pod uses it any more.

- The claim is `Pending` until the first pod uses it. This is normal.
- The size is not enforced. Watch how much your application writes, because it shares the disk with the whole server.
- You can't make a volume larger later. As the size is not enforced, this rarely matters.
- The volume is on the disk of the server only. If the disk fails, the data is gone.
- The backup of the operator does not include volumes. Agree with them on how your data is saved, or let your application write its own backup to another place.

Use the strategy `Recreate` for a database, or for any program that must not run twice on the same files. All pods are on one server, so `ReadWriteOnce` does not stop two pods from using the same volume at the same time.

## Pass settings and passwords

Keep settings outside the image, in a ConfigMap. Keep passwords and keys in a Secret.

```bash
kubectl create configmap app-config --from-literal=MODE=site
kubectl create secret generic app-secret --from-file=PASSWORD=password.txt
```

Use both as environment variables of a container:

```yaml
envFrom:
  - configMapRef:
      name: app-config
  - secretRef:
      name: app-secret
```

A running pod does not see a change of these variables. Restart the application after a change:

```bash
kubectl rollout restart deployment/store
```

Secrets are encrypted on the disk only if the operator [turned this on](access.md#encrypt-secrets) before the first start of the cluster. Everyone who can read Secrets in your namespace sees them in plain text.
