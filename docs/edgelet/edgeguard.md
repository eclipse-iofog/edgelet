---
title: Edge Guard hardware attestation
description: How Edge Guard fingerprints node hardware, what a change does to the node, and how to turn it on, test it and provision the node again.
audience: operator
---

# Edge Guard hardware attestation

Edge Guard checks at a set interval that a node still runs on the same hardware. It fingerprints the host and compares the result with a baseline stored in SQLite. When they differ in several readings in a row, Edgelet warns the Controller, deprovisions the node and drops the baseline. This page explains how to configure Edge Guard, what it checks, and what to do after a mismatch.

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

Edge Guard needs a provisioned node, that is, an `iofogUuid` and a private key in SQLite. You can set `edgeGuardFrequency` before you provision the node. Edgelet keeps the value, and Edge Guard starts when the node is provisioned. The value also stays after a deprovision, for the next provisioning.

Use an interval such as 3600 seconds in production. Short intervals, such as 10 seconds, are for testing.

## How a check works

1. Collect a hardware fingerprint for the platform (see [What the fingerprint contains](#what-the-fingerprint-contains)).
2. On the first check, read the hardware for one minute, so that devices that start late are included, and longer while the readings are not the same. Then sign the fingerprint into an Edge Guard JWT and store it in `agent_edgeguard_signature`. This is the baseline.
3. On later checks, compare the fingerprint with the baseline, section by section.
4. If a section differs, read the hardware again three times, 20 seconds apart. Only a section that differs in every reading is a hardware change (see [When the hardware changes](#when-the-hardware-changes)). A USB device that reconnects during this minute is not one.

A section that cannot be read is not a difference. Edgelet reads it again in the same way, and logs a warning when it stays unreadable. A section that could not be read for the baseline joins it once it can be read. So does a value that did not exist before, for example after a kernel update. A new USB, PCI or network device, disk or memory module is a change.

Edgelet writes the baseline only when it changes.

The baseline has a format version. When a new version of Edgelet reads other parts of the hardware, it replaces the older baseline at its first check and does not deprovision the node.

## What the fingerprint contains

On Linux, `internal/edgeguard/fingerprint_linux.go` collects:

| Category | Examples |
| --- | --- |
| System (DMI) | Product UUID, serial, vendor, model |
| BIOS | Vendor, version |
| CPU | Vendor, model, number of processors, also of those that are turned off |
| PCI devices | Slot, class, vendor and device IDs |
| Root disk | Serial, WWN and model of the disks below the root file system, also through LVM and encryption. The name, such as `vda`, only for a disk without a serial and a WWN. |
| Network cards | Built-in MAC. Link state is a separate lock. |
| USB devices | Bus path, vendor and product IDs |
| Board (device tree) | Model, compatible and serial, for example on a Raspberry Pi |
| Optional | `machine-id`, TPM present, secure boot, memory modules |

macOS and Windows have their own collectors: `fingerprint_darwin.go` and `fingerprint_windows.go`.

Which interfaces are included, how link state is locked and which changes deprovision a node are listed in [What counts as a hardware change](modules/edgeguard.md#what-counts-as-a-hardware-change).

In a VM, the virtual USB and PCI devices are part of the fingerprint. With Lima or Apple Virtualization, the fingerprint stays the same across reboots as long as the VM definition doesn't change. Integration tests can set `edgeGuardFrequency: 0` when they don't test attestation.

## When the hardware changes

When a hardware change is confirmed, Edgelet:

1. Logs what changed.
2. Sets the supervisor status to `WARNING` with a `warningMessage` such as `HW signature changed: usbDevices, rootDisk`.
3. Sends its status to the Controller. Without a connection to the Controller, for example right after a start, it tries for two minutes.
4. Deprovisions the node (`Deprovision(false)`), which clears the credentials through the normal deprovision path. This also happens when the Controller did not get the warning.
5. Deletes the stored baseline JWT.

Find out what changed on the hardware before you provision the node again. The log of Edgelet names each part that changed, with the old and the new value. Serial numbers and IDs are shortened there, MAC addresses are not. Any of these is enough for a mismatch: a locked-down port coming up, a USB device plugged in or out, a network interface added or removed, a disk change, or a change in VM identity. A port that was up and loses carrier is only logged locally and doesn't deprovision the node.

## Provision the node again

When provisioning succeeds, Edgelet:

- deletes the Edge Guard baseline row, because the node has a new private key;
- clears the supervisor's warning message and returns the status from `WARNING` to `RUNNING` where it applies;
- creates a new baseline, if `edgeGuardFrequency` is above `0`.

The Controller clears the warning when it receives the next status. Check that the status reaches it.

## Turn Edge Guard on or off

| Action | What happens |
| --- | --- |
| Set the frequency above `0` on a provisioned node | The first check starts at once and sets the baseline after one minute. |
| Set the frequency above `0` on an unprovisioned node | Edge Guard starts when the node is provisioned. |
| Set the frequency to `0` | The timer stops and the baseline is deleted from SQLite. |
| Deprovision | The checks stop; the baseline and the credentials are deleted. The frequency stays. |
| Change the frequency from `0` to a value above `0` | The baseline is reset; the first check sets a new one. |

## Check that Edge Guard works

After a deploy, or after you change Edge Guard settings:

1. Provision the node. Check that `agent_credentials` has a row (`id=1`) with a non-empty `private_key_b64`.
2. Set `edgeGuardFrequency` above `0`. Check that `agent_edgeguard_signature` has a row after a little more than one minute.
3. Wait two intervals. With unchanged hardware, the node stays provisioned.
4. Set `edgeGuardFrequency: 0`. Check that the signature row is gone.
5. Set `edgeGuardFrequency` above `0` on an unprovisioned node and then provision it. Check that the value is the same on the node and on the Controller, and that the signature row appears.
6. Provision again after a mismatch. Check that the local status has no warning and that the next status sent to the Controller has an empty `warningMessage`.
7. Deprovision. Check that `agent_credentials` and `agent_edgeguard_signature` are empty.

## Related pages

- [Deploy Edgelet in production](deployment.md): provisioning
- [Edgelet persistence](persistence.md): SQLite tables
- [Troubleshoot Edgelet](troubleshooting.md): daemon and Controller connection problems
- [Edge Guard module](modules/edgeguard.md): fingerprint diff and link lock in detail
