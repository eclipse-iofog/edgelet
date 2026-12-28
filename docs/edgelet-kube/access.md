---
title: Edgelet Kube access and Secrets
description: "Protect the admin files of Edgelet Kube, give a user limited rights with a certificate, and encrypt Secrets in the cluster database."
audience: operator
---

# Edgelet Kube access and Secrets

This page shows how to control who can use an Edgelet Kube cluster, and how to encrypt Secrets. It is for operators.

The API accepts no anonymous access. Rights come from Kubernetes RBAC.

## Files to protect

Whoever has one of these controls the cluster:

- The admin file `/etc/edgelet-kube/edgelet-kube.yaml`
- The directory `/var/lib/edgelet-kube/server`
- Every backup file

Only root can read them by default.

## Give a user limited rights

Make a kubeconfig file for each user instead of sharing the admin file. This example lets the user `alex` manage applications in the namespace `shop`, and nothing else. Run the commands with the admin kubeconfig.

1. Create the namespace and the rights:

   ```bash
   kubectl create namespace shop
   kubectl create rolebinding alex-admin --clusterrole=admin --user=alex -n shop
   ```

2. Create a key and a certificate request:

   ```bash
   openssl genpkey -algorithm ed25519 -out alex.key
   openssl req -new -key alex.key -subj "/CN=alex" -out alex.csr
   ```

3. Let the cluster sign the request for one year:

   ```bash
   cat <<EOF | kubectl apply -f -
   apiVersion: certificates.k8s.io/v1
   kind: CertificateSigningRequest
   metadata:
     name: alex
   spec:
     request: $(base64 -w0 < alex.csr)
     signerName: kubernetes.io/kube-apiserver-client
     expirationSeconds: 31536000
     usages: [client auth]
   EOF
   kubectl certificate approve alex
   kubectl get csr alex -o jsonpath='{.status.certificate}' | base64 -d > alex.crt
   ```

4. Write the kubeconfig file. Replace `192.0.2.10` with the address of your host:

   ```bash
   kubectl config view --raw --minify \
     -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > ca.crt
   export KUBECONFIG=alex.yaml
   kubectl config set-cluster site --server=https://192.0.2.10:6443 \
     --certificate-authority=ca.crt --embed-certs=true
   kubectl config set-credentials alex --client-certificate=alex.crt \
     --client-key=alex.key --embed-certs=true
   kubectl config set-context alex --cluster=site --user=alex --namespace=shop
   kubectl config use-context alex
   unset KUBECONFIG
   ```

5. Send only `alex.yaml`, on a safe channel, and delete `alex.key`.

You can't withdraw a certificate before it ends. To take the rights away earlier, delete the role binding.

## Encrypt Secrets

Secrets are stored unencrypted in the database by default. To encrypt them, set `secrets-encryption: true` before the first start. You can't turn encryption on or off for an existing cluster.

The key is in the data directory, so this protects a copy of the database, not a stolen disk. For that, encrypt the disk.
