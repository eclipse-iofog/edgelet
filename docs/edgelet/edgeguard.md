---
title: Edge Guard hardware attestation
description: How Edge Guard fingerprints node hardware, what a change does to the node, and how to turn it on, test it and provision the node again.
audience: operator
---

# Edge Guard hardware attestation

Edge Guard checks at a set interval that a node still runs on the same hardware. It fingerprints the host and compares the result with a baseline stored in SQLite. When they differ, Edgelet warns the Controller, deprovisions the node and drops the baseline. This page explains how to configure Edge Guard, what it checks, and what to do after a mismatch.

The code is in `internal/edgeguard/`. The baseline is the `agent_edgeguard_signature` table; see [Edgelet persistence](persistence.md).

## Configure Edge Guard

| Key | Unit | Meaning |
| --- | --- | --- |
| `edgeGuardFrequency` | Seconds | Interval between checks. `0` turns Edge Guard off. |

```yaml
profiles:
  production:
    edgeGuardFrequency: 3600
```

Edge Guard needs a provisioned node, that is, an `iofogUuid` and a private key in SQLite. On an unprovisioned node, Edgelet sets `edgeGuardFrequency` to `0` at runtime.

Use an interval such as 3600 seconds in production. Short intervals, such as 10 seconds, are for testing.

## How a check works

1. Collect a hardware fingerprint for the platform (see [What the fingerprint contains](#what-the-fingerprint-contains)).
2. Canonicalise it as JSON and compute a SHA-256 hash, encoded as base64.
3. Sign the hash into an Edge Guard JWT, with a `hash` claim and the standard time claims.
4. On the first check, store the JWT in `agent_edgeguard_signature`.
5. On later checks, compare the new hash with the `hash` claim of the stored JWT.
6. If they match, Edgelet can refresh the JWT with new time claims. Nothing else happens.
7. If they differ, Edgelet treats it as a hardware change (see [When the hardware changes](#when-the-hardware-changes)).

Edgelet compares the `hash` claim, not the whole JWT. Each signing produces a new JWT (`iat`, `exp`, `jti`), even when the hardware is the same.

## What the fingerprint contains

On Linux, `internal/edgeguard/fingerprint_linux.go` collects:

| Category | Examples |
| --- | --- |
| System (DMI) | Product UUID, serial, vendor, model |
| BIOS | Vendor, version |
| CPU | Vendor, model, core count (from gopsutil) |
| PCI devices | Slot, class, vendor and device IDs |
| Root disk | Device ID |
| Primary network interfaces | Name, MAC. Link state is a separate lock. |
| USB devices | Bus path, vendor and product IDs |
| Optional | `machine-id`, TPM, secure boot, memory modules |

macOS and Windows have their own collectors: `fingerprint_darwin.go` and `fingerprint_windows.go`.

Which interfaces are included, how link state is locked and which changes deprovision a node are listed in [What counts as a hardware change](modules/edgeguard.md#what-counts-as-a-hardware-change).

In a VM, the virtual USB and PCI devices are part of the fingerprint. With Lima or Apple Virtualization, the fingerprint stays the same across reboots as long as the VM definition doesn't change. Integration tests can set `edgeGuardFrequency: 0` when they don't test attestation.

## When the hardware changes

When the hash differs from the baseline, Edgelet:

1. Sets the supervisor status to `WARNING` with `warningMessage` `HW signature changed`.
2. Sends its status to the Controller at once.
3. Deprovisions the node (`Deprovision(false)`), which clears the credentials through the normal deprovision path.
4. Deletes the stored baseline JWT.

Find out what changed on the hardware before you provision the node again. Any of these is enough for a mismatch: a locked-down port coming up, a USB device plugged in or out, a network interface added or removed, a disk change, or a change in VM identity. A port that was up and loses carrier is only logged locally and doesn't deprovision the node.

## Provision the node again

When provisioning succeeds, Edgelet:

- deletes the Edge Guard baseline row, because the node has a new private key;
- clears the supervisor's warning message and returns the status from `WARNING` to `RUNNING` where it applies;
- creates a new baseline at the next check, if `edgeGuardFrequency` is above `0`.

The Controller clears the warning when it receives the next status. Check that the status reaches it.

## Turn Edge Guard on or off

| Action | What happens |
| --- | --- |
| Set the frequency above `0` on a provisioned node | The timer starts; the first check sets the baseline. |
| Set the frequency to `0` | The timer stops and the baseline is deleted from SQLite. |
| Deprovision | The frequency is set to `0`; the baseline and the credentials are deleted. |
| Change the frequency from `0` to a value above `0` | The baseline is reset; the first check sets a new one. |

## Check that Edge Guard works

After a deploy, or after you change Edge Guard settings:

1. Provision the node. Check that `agent_credentials` has a row (`id=1`) with a non-empty `private_key_b64`.
2. Set `edgeGuardFrequency` above `0`. Check that `agent_edgeguard_signature` has a row after the first check.
3. Wait two intervals. With unchanged hardware, the node stays provisioned.
4. Set `edgeGuardFrequency: 0`. Check that the signature row is gone.
5. On an unprovisioned node with `edgeGuardFrequency` above `0`, check that the runtime value is `0`.
6. Provision again after a mismatch. Check that the local status has no warning and that the next status sent to the Controller has an empty `warningMessage`.
7. Deprovision. Check that the frequency is `0` and that `agent_credentials` and `agent_edgeguard_signature` are empty.

## Related pages

- [Deploy Edgelet in production](deployment.md): provisioning
- [Edgelet persistence](persistence.md): SQLite tables
- [Troubleshoot Edgelet](troubleshooting.md): daemon and Controller connection problems
- [Edge Guard module](modules/edgeguard.md): fingerprint diff and link lock in detail
