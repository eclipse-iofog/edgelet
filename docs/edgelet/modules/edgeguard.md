---
title: Edge Guard module
description: How the Edge Guard loop fingerprints hardware, diffs it against the baseline, locks link state and decides what deprovisions a node.
audience: contributor
---

# Edge Guard module

Edge Guard is the daemon hardware attestation loop. It fingerprints the host, signs a baseline JWT, stores it in SQLite, and on a confirmed fingerprint change triggers controller warning + agent deprovision.

Code: `internal/edgeguard/`

Operator guide: [Edge Guard hardware attestation](../edgeguard.md) (configuration, fingerprint sources, mismatch behavior)

## Purpose

- Periodic hardware fingerprint collection (platform-specific)
- Store the fingerprint as the baseline, in an Edge Guard JWT
- Compare a new fingerprint with the baseline, section by section, over several readings
- POST warning + deprovision on real hardware change
- Disable cleanly when `edgeGuardFrequency=0`

## Dependencies

| Depends on | Reason |
|------------|--------|
| `auth` | `GenerateEdgeGuardJWT()`, `EdgeGuardBaselineFromJWT()` |
| `store` | `agent_edgeguard_signature` singleton row |
| `config` | `edgeGuardFrequency`, `iofogUuid`, private key |
| `fieldagent` | Deprovision + status POST on mismatch |
| `statusreporter` | Warning message on supervisor status |

| Used by | Reason |
|---------|--------|
| `supervisor` | Started last in module sequence |

## Lifecycle

### Start

`(*Manager).Start()`:

1. Frequency 0: delete the stored baseline and run no worker
2. Otherwise start the worker. It checks at once and then every `edgeGuardFrequency` seconds. On an unprovisioned node it waits, and checks within seconds after the provisioning

`Start()` does not wait for the first check.

### Stop

Cancel the worker. A check that waits for its next reading or for the Controller ends without an action.

### Config update

`InstanceConfigUpdated()` starts a new worker when the frequency changed. The worker itself notices a new `iofogUuid` or private key. Turning Edge Guard on deletes the old baseline first. The new worker waits until the old one has ended.

## Attestation flow

```mermaid
flowchart TD
    FP["Collect and normalize the fingerprint"]
    BASE{"Baseline of this format version?"}
    NEW["Read for one minute, store the baseline"]
    CMP{"Does a section differ?"}
    OK["Done"]
    AGAIN{"Three more readings, 20 s apart: still different?"}
    WARN["Log the change, send the warning (up to 2 min)"]
    BAD["Deprovision, delete the baseline"]

    FP --> BASE
    BASE -->|no| NEW
    BASE -->|yes| CMP
    CMP -->|no| OK
    CMP -->|yes| AGAIN
    AGAIN -->|no| OK
    AGAIN -->|yes| WARN --> BAD
```

The JWT has the claims `schema` (`fingerprintSchema`) and `fingerprint` (the normalized payload). Raise `fingerprintSchema` with every change of what is read or how: a baseline of another version is replaced and not compared. Without that, an upgrade deprovisions nodes. An earlier Edgelet also replaces a baseline of this format after a downgrade.

## What counts as a hardware change

A hardware change is a section of the fingerprint that differs from the baseline in four readings. Edge Guard lowercases and trims strings and sorts device lists before it compares. NIC link state is not compared like the rest: the state in the baseline is a lock, see [NIC link state](#nic-link-state).

A value that is there but cannot be read puts its section in `unreadable`. Such a section is neither equal nor different. A file that does not exist, or that the device does not support, is an empty value. An empty value in the baseline that has content now joins the baseline, for example the serial of a disk with the same model. A new PCI, USB or network device, disk or memory module is a change, and so is a serial for a disk of which only the name was known. A machine ID that is gone counts as unreadable.

A different value, a new or removed MAC, a USB change, or a locked-down port becoming up sets daemon status to `WARNING`, sets `warningMessage` to `HW signature changed: ` and the names of the sections, `PUT`s that status to the controller, then deprovisions. The Controller looks for the text `HW signature changed`, so it must stay. `securityViolationInfo` is not sent by Edgelet. The controller builds that field from the warning.

### Fields that are compared

| Field | Compared values | A change means |
|---|---|---|
| System | Product UUID, serial, vendor, model | Board identity or a VM move |
| BIOS | Vendor, version | Firmware change |
| Motherboard | Product, serial | Board swap |
| CPU | Vendor, model name, family, model, stepping, number of processors (`/sys/devices/system/cpu/present` on Linux, physical cores elsewhere) | CPU identity change. Load, frequency and processors that are turned off are not included. |
| PCI | Slot, class, vendor, device, subsystem vendor, subsystem device. Virtual functions are skipped. | Card added, removed, or moved to another slot |
| Root disk | Serial, WWN, model. The device name only when the disk has no serial and no WWN. | Root disk replaced |
| NICs | Built-in MAC, and the name when several ports have the same MAC. Link state is the separate lock below. | Adapter added or removed |
| USB | Bus path, vendor, product, manufacturer, product name, serial | Plug, unplug, or a different port. USB hubs are skipped. |
| Optional | Memory-module locator, serial, part number; secure boot; TPM present and EK hash; `/etc/machine-id` | DIMM, secure-boot, TPM identity, or machine-id change. A machine ID that lasts for one boot only (`/run/machine-id`) is skipped. |
| Device tree | Model, compatible, serial | Board identity, on most Arm boards |

Empty DMI placeholders (`none`, `not specified`, `not available`, `unknown`, `to be filled by o.e.m.`) are omitted.

### NIC link state

Linux link state is `/sys/class/net/<iface>/carrier`. Edge Guard stores one of three values:

| Value | Meaning |
|---|---|
| `1` | Interface is administratively up and the PHY has carrier |
| `0` | Interface is administratively up and the PHY has no carrier |
| `unknown` | `carrier` could not be read, which is what Linux returns when the interface is administratively down |

IP addresses, routes, and whether packets flow are not part of the fingerprint.

On Linux, an interface is a network card when `/sys/class/net/<iface>/device` exists, whatever its name is. VLANs, bridges, container interfaces and virtual functions are left out. That includes USB Ethernet adapters. The MAC is the built-in one that the driver reports, so a bond or a changed address is no new card. A card without a built-in address, which gets a random one at each start, is compared by its name.

The lock is the link state stored when the baseline was taken. A port that had a link in any of the readings for the baseline is stored as `1`. It is not rewritten when carrier drops, so the link coming back is not a new cable.

| Locked state | Live state | Result |
|---|---|---|
| `0` or `unknown` | `1` | Deprovision |
| `1` | `0` or `unknown` | Local log only. The node stays provisioned. |
| `0` | `unknown`, or the reverse | No deprovision |
| any | same | No deprovision |

A downward change is logged once per transition for the life of the process. It does not set `warningMessage` and does not `POST` status. A restart may log one more line if the link is still down.

Ethernet cabled to a modem. A direct cable into a modem that is powered off moves a locked-up port from `1` to `0` or `unknown` while the host interface stays in the baseline. The node stays provisioned. A switch left powered between the host and the modem keeps the host link up, so shutting the modem down does not change `linkState`. Plugging a cable into a port that was locked down (`0` or `unknown` to `1`) deprovisions.

USB modem that shows up as an Ethernet adapter. The identity is the adapter MAC, not the cellular session inside the modem. Unplugging the stick removes that NIC and deprovisions. Losing cellular data while the stick stays plugged in and enumerated leaves the MAC in place. If that port was locked up, carrier loss only logs. If it was locked down, carrier becoming `1` deprovisions.

Wi-Fi. The identity is the built-in MAC of the radio, with the name `wifi`, so that random addresses during a scan and extra interfaces of a hotspot are no change. On Linux, the link is not locked: connecting to a network or losing it does not deprovision.

Cellular interfaces (`DEVTYPE=wwan`) are not in the list, because their MAC can belong to the session. The modem is in the USB or PCI list: unplugging it deprovisions, losing the session does not.

## Configuration

| Key | Effect |
|-----|--------|
| `edgeGuardFrequency` | Interval seconds; 0 disables |
| `iofogUuid` | Must be set (provisioned) for attestation to run |

On an unprovisioned agent, the value stays in the configuration and no check runs. It is posted to the Controller with the first config post after the provisioning.

## Data and persistence

| Table | Content |
|-------|---------|
| `agent_edgeguard_signature` | Latest attestation JWT (`id=1`) |

On disable, signature row is deleted.

## External APIs

No direct HTTP. Side effects:

- Controller client deprovision path
- Controller status POST with warning
- Clears supervisor warning after successful re-provision (Controller client)

## Observability

- Log module name: `"Edge Guard Manager"`
- Not in `modulesStatus[]` fixed array; warning via `SupervisorStatus.warningMessage`

## Failure modes

| Symptom | Typical cause |
|---------|----------------|
| Unexpected deprovision | Hardware change; locked-down port becoming up; USB plug or unplug; new or removed NIC; VM migration. The log has the old and the new value. |
| Attestation skipped | Frequency 0 or unprovisioned |
| `Edge Guard could not read and did not check` | A source gives an error in every reading |
| `The hardware readings are not stable` | The readings differ from each other. No section differed from the baseline in all of them, or there is no baseline yet |
| `Edge Guard check failed` | The database or the signing key is not available. The next check tries again. |

Platform fingerprint collection: `fingerprint_linux.go`, `fingerprint_darwin.go`, etc.

## Code map

| File | Role |
|------|------|
| `manager.go` | Start/stop, check worker, confirmation, warning and deprovision |
| `fingerprint_*.go` | Platform fingerprint collectors |
| `fingerprint_types.go`, `fingerprint_diff.go` | Normalized payload, its version, and the comparison |
| `link_lock.go` | Lock of ports without a link |
| `permanent_mac_linux.go` | Built-in MAC of a card (`ethtool -P`) |

Related: [Auth module](auth.md), [Controller client module](fieldagent.md), [SQLite store module](store.md), [Edge Guard hardware attestation](../edgeguard.md).
