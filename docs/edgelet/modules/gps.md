---
title: GPS module
description: How Edgelet's GPS manager resolves node coordinates in auto, dynamic, manual and off modes and reports them to the Controller.
audience: contributor
---

# GPS module

The GPS manager resolves agent geographic coordinates for Controller reporting. It supports `auto`, `dynamic`, `manual`, and `off`, and starts initialization asynchronously.

Code: `internal/gps/`

## Purpose

- Read coordinates from a serial GPS device, from IP geolocation, or from manual config
- Expose `gpsStatus` on `edgelet system info` and on the Controller status post
- Post latitude and longitude to the Controller when the stored coordinates change

## Dependencies

| Depends on | Reason |
|------------|--------|
| `config` | GPS mode, manual coordinates, device path, scan frequency |
| `fieldagent` | Posts latitude and longitude when the GPS callback runs |

| Used by | Reason |
|---------|--------|
| `supervisor` | Started before EdgeletAPI; wires the GPS config callback |
| `edgeletapi` | `GET/POST /v1/system/gps`, `gpsStatus` on `GET /v1/system/info` |
| `fieldagent` | `gpsStatus` on the Controller status post |

## Modes

| Mode | Behavior |
|------|----------|
| `off` | No coordinate collection |
| `manual` | Static `gpsCoordinates` from config. `POST /v1/system/gps` switches to this mode |
| `dynamic` | Serial NMEA device (`gpsDevice`). IP geolocation runs only when that device cannot be read |
| `auto` | IP geolocation only |

`gpsScanFrequency` is the scan interval in seconds. With `0` there are no scans: `dynamic` does not read the device and has the status `OFF`, and `auto` does one IP lookup at the start and after a reload of the configuration.

Implementation split: `manager.go`, `device.go`, `port_unix.go`, `nmea/`, `web.go`.

## Dynamic mode

One goroutine reads the receiver all the time and keeps the newest position. A scan takes that position and does not read the port, so it never gets an old one.

Edgelet opens the device read-only and sets a serial port to raw mode. The port does not become the controlling terminal of Edgelet, so nothing that the receiver sends, and no unplugging, turns into a signal for the daemon. Raw mode means 8 data bits and no parity. Edgelet does not set the speed; the port must already have the speed of the receiver. Windows is not supported and gives a device error.

Each line is searched for an NMEA sentence, also behind binary data. Only a sentence with a correct checksum counts as data. `RMC` and `GGA` give the position; the newest one wins. A valid fix is stored as `lat,lon` with five decimal places.

A scan gets one of these results:

| Receiver | Result |
|----------|--------|
| Newest position sentence has a fix, and is at most 30 seconds old | That position, `HEALTHY` |
| Sends NMEA data, without a fix or without position sentences | The last position from the receiver stays, `NO_FIX` |
| Opened less than 30 seconds ago, no data yet | No change |
| No readable data for 30 seconds, or the device cannot be opened | One IP lookup, `DEVICE_ERROR` |

After an error, and when the device is missing at the start, Edgelet opens the device again: after 1 second, then with a growing delay of up to 30 seconds. An unplugged receiver works again after it is plugged in, when it gets the same path. A udev rule can give the receiver a fixed name, such as `/dev/gps0`.

The first position after the device was opened is stored at once. It does not wait for the next scan.

The Controller GPS post (`config/gps`) runs only when that five-decimal string changes. The first position after a start counts as a change. Nothing is posted while the Controller is not connected. A repeated fix at the same rounded position does not post again. The status post still carries `gpsStatus` on its normal interval.

## Lifecycle

### Sessions

Each set of GPS settings has a session: one goroutine that finds the position, and in `dynamic` mode the receiver. Only the current session can change the status or the coordinates. An IP lookup that ends after the mode changed is dropped, so it cannot replace coordinates that were set by hand.

### Start

`Start()` starts a session and returns. It does not wait for the network or the receiver.

### Config update

With the same GPS settings, the session goes on, the receiver stays open, and the position is found and stored again, because a reload replaces `gpsCoordinates` with the value in `config.yaml`. With other GPS settings, the old session ends, its device is closed, and a new session starts.

### Stop

End the session and close the device.

## Configuration

GPS settings live in config profiles and in Controller-pushed fog config. Keys: `gpsMode`, `gpsDevice`, `gpsScanFrequency`, `gpsCoordinates`. See [Edgelet configuration reference](../config.md).

The supervisor registers `SetGPSConfigCallback`. That callback posts coordinates; it does not run on every config reload. A reload calls `InstanceConfigUpdated`, see [Config update](#config-update).

## Module status

| Property | Value |
|----------|-------|
| StatusReporter index | `6` (`utils.GPSManager`) |

`gps.Status` stores only the health value. Coordinates stay on `gpsCoordinates`. `edgelet system info` and the Controller status field `gpsStatus` both read this health value.

| `gpsStatus` | Meaning |
|-------------|---------|
| `HEALTHY` | The receiver has a fix, the IP lookup of `auto` worked, or `manual` is in use |
| `NO_FIX` | The receiver sends data without a fix, or `dynamic` has just started. Previous device coordinates stay. No IP lookup |
| `DEVICE_ERROR` | The device is missing, not set, cannot be read, or sent no readable data for 30 seconds. Each scan does one IP lookup. A successful lookup leaves this status in place |
| `IP_ERROR` | The IP lookup failed |
| `OFF` | Mode is `off`, or `dynamic` with `gpsScanFrequency` `0` |

A change into `NO_FIX` logs `GPS no fix; keeping last coordinates`. A later valid fix logs `GPS fix acquired`.

## External APIs

| Route | Role |
|-------|------|
| `GET /v1/system/info` | Includes `gpsStatus` with the GPS config fields |
| `GET /v1/system/gps` | Current `lat` and `lon` |
| `POST /v1/system/gps` | Body `lat` and `lon`. Sets mode to `manual` and persists `gpsCoordinates` |

Controller sync is `PATCH config/gps` with `latitude` and `longitude`, and `gpsStatus` on the status post.

## Observability

- Log module: `"GPS Manager"` for mode and status changes
- Log module: `"GPS Device Handler"` for the serial read
- Log module: `"GPS Web Handler"` for IP geolocation

## Failure modes

| Symptom | Typical cause |
|---------|----------------|
| `gpsStatus` `NO_FIX` | Receiver has no satellite fix yet. Coordinates are unchanged |
| `gpsStatus` `DEVICE_ERROR` | Device missing, port silent, wrong speed of the port, or open failed. The log has the reason. Coordinates may come from IP geolocation |
| `gpsStatus` `IP_ERROR` | IP lookup failed. Previous coordinates stay |
| Coordinates never move | `gpsScanFrequency` is `0`, mode is `off` or `manual`, or scans stay on `NO_FIX` |

## Code map

| File | Role |
|------|------|
| `manager.go` | Sessions, status, Controller post gate |
| `device.go` | Background reader of the receiver, reconnect |
| `port_unix.go` | Opens the device |
| `web.go` | IP geolocation |
| `nmea/` | `RMC` and `GGA` parsing |
| `status.go` | `gpsStatus` values |

Related: [Controller client module](fieldagent.md), [EdgeletAPI module](edgeletapi.md), [Status reporter module](statusreporter.md).
