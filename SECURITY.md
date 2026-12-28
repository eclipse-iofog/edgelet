# Security Policy

## Supported versions

| Version | Supported |
|---------|-----------|
| `v1.0.0-beta.2` and later pre-releases on `develop` | Yes |
| Earlier migration / dev builds | No |

## Reporting a vulnerability

If you believe you have found a security issue in Edgelet:

1. **Do not** open a public GitHub issue for exploitable vulnerabilities.
2. Email **security@datasance.com** with:
   - A description of the issue and impact
   - Steps to reproduce (proof-of-concept if available)
   - Affected version / commit and platform (linux embed, docker/podman, desktop)
3. We aim to acknowledge reports within **5 business days** and provide a remediation timeline when confirmed.

For non-security bugs, use the public issue tracker or `CONTRIBUTING.md`.

## Security gates (maintainers)

Before release tags, run:

```bash
make security-code   # gosec on ./cmd ./internal ./pkg
make vulncheck       # govulncheck@v1.11.0 + go mod verify
make vulncheck-kube  # same for the kube module (edgelet-kube)
```

- **gosec** is intentionally **not** in golangci-lint; static analysis is scoped to edgelet module trees.
- **govulncheck** scans `./cmd/... ./internal/... ./pkg/...`. Goal: **zero** vulnerabilities affecting call paths.
- **govulncheck (kube)** scans `./cmd/...` and `./internal/...` in `kube/`, with the exceptions listed below.
- CI: [`.github/workflows/govulncheck.yml`](.github/workflows/govulncheck.yml) (on `go.sum` or `kube/go.sum` push, daily cron, manual dispatch) and the lint job of [`.github/workflows/ci-kube.yml`](.github/workflows/ci-kube.yml).

## Dependency updates (beta)

- Go toolchain: track [Go security releases](https://go.dev/doc/devel/release#security); bump `go` in `go.mod` and CI pins promptly.
- Modules: `go get -u` / Dependabot PRs reviewed against `make vulncheck`.
- Embedded runtime pins (containerd, crun, CNI).

## Known vulnerability exceptions

`make vulncheck` must pass with **zero** vulnerabilities affecting edgelet call paths. There are **no** active exceptions for the edgelet module.

`make vulncheck-kube` allows the exceptions below for the kube module (edgelet-kube) only. They are listed in `kube/scripts/vulncheck.sh` `ALLOWED_VULNS`.

| GO ID | CVE / GHSA | Component | Rationale | Fix timeline |
|-------|------------|-----------|-----------|--------------|
| GO-2025-3521 | CVE-2025-1767, GHSA-3wgm-2gw2-vh5m | `k8s.io/kubernetes` (kubelet gitRepo volume) | The advisory lists no fixed version. Kubernetes 1.36 and later refuse to mount a `gitRepo` volume, and no setting turns it back on. edgelet-kube has Kubernetes 1.37.2. The advisory names no symbols, so govulncheck reports every use of the module. | Re-check on every Kubernetes bump; remove when a fixed version is listed. |
| GO-2025-3547 | CVE-2024-7598, GHSA-r56h-j38w-hrqq | `k8s.io/kubernetes` (kube-apiserver) | The advisory lists no fixed version. It is about pods that run without their NetworkPolicy while a namespace is deleted. Kubernetes 1.37.2, which edgelet-kube has, deletes the pods of a namespace before its other objects, and no setting changes that. The advisory names no symbols, so govulncheck reports every use of the module. | Re-check on every Kubernetes bump; remove when a fixed version is listed. |
| GO-2026-5354 | GHSA-fcmh-qfxc-w685 | `github.com/cloudnativelabs/kube-router/v2` (BGP routing) | No fixed version is listed. The advisory is about BGP peer passwords in the log. edgelet-kube uses only the network policy packages of kube-router. The routing package is not in the program, and there is no setting for a peer password. The advisory names no symbols, so govulncheck reports every use of the module. | Re-check on every kube-router bump; remove when a fixed version is listed. |

Previously accepted exceptions removed after dependency fixes:

- **GO-2026-5932** — transitive `golang.org/x/crypto/openpgp` via `ocicrypt` / `imgcrypt` on embedded containerd (`containerEngine: edgelet`). Resolved by pinning `github.com/containers/ocicrypt v1.3.2` and `github.com/containerd/imgcrypt/v2 v2.0.3` (ProtonMail `go-crypto/openpgp`).
- **GO-2026-4887** / **GO-2026-4883** — legacy `github.com/docker/docker` client SDK; removed after migrating to `github.com/moby/moby/client@v0.4.1`.

## Exception policy

New exceptions require:

1. Entry in this table (GO ID, CVE if any, component, rationale, fix timeline).
2. Matching ID in `scripts/vulncheck.sh` (edgelet) or `kube/scripts/vulncheck.sh` (edgelet-kube) `ALLOWED_VULNS`.
3. Brief note under **Known limitations** in `CHANGELOG.md` (edgelet) or `kube/CHANGELOG.md` (edgelet-kube) at next release (15-4).

Undocumented findings **fail** `make vulncheck` and CI.
