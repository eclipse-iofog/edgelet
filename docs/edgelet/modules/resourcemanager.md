---
title: Resource manager (removed)
description: The resource manager module that posted host hardware and USB inventory was removed from Edgelet. This page records what replaced it.
audience: contributor
---

# Resource manager (removed)

Host hardware and USB inventory posting to the controller has been removed. There is no Resource Manager module, no `hal/hw` / `hal/usb` client, and no `deviceScanFrequency` config key.

Edge Guard is not this module. Host fingerprint / deprovision attestation remains: see [Edge Guard hardware attestation](../edgeguard.md) and [Edge Guard module](edgeguard.md).

Host CPU / memory / disk sampling is Resource Consumption, not Resource Manager: see [Resource consumption module](resourceconsumption.md).

The StatusReporter module index slot that used to map to Resource Manager is unused (indexes are not reshuffled).
