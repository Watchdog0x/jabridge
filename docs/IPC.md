# Make an app with Jabridge

Your app talks to the Jabridge service. The service handles the devices.
Build a GNOME, KDE, Hyprland frontend, a status bar or your own desktop app.

![The menu, commands and your app share the Jabridge service](ipc-overview.svg)

## Try it without writing code

Start the service as your normal user:

```bash
jabridge service start
jabridge ipc ping
jabridge ipc capabilities
jabridge ipc devices
jabridge ipc settings headset
jabridge ipc sound
jabridge ipc watch
```

Press Ctrl+C to stop watching. Use `controller` or `dongle` instead of
`headset` for their settings. Some devices have no battery or supported settings.

To pair a headset from the shell, start a scan while the headset is in Bluetooth
pairing mode, read the discovered indices and the session token, then connect the
chosen one:

```bash
jabridge ipc bt search
jabridge ipc bt status
jabridge ipc bt connect INDEX SESSION
```

`bt stop` cancels a scan. Pairing is a device write and is only offered for
dongles that support it; check `devices.list` for `searchConnect`. See
[Pair a headset with a Link dongle](PAIRING.md) for the full pairing steps.

## Read devices from Python

This example needs Python 3; Jabridge itself does not. Save it as `devices.py`,
start the service, then run `python3 devices.py`. It only reads state.

```python
import json
import os
import socket

path = os.environ.get("JABRIDGE_SOCKET")
if not path:
    runtime = os.environ.get("XDG_RUNTIME_DIR")
    if not runtime:
        raise SystemExit("Run from your normal desktop session.")
    path = os.path.join(runtime, "jabridge.sock")

with socket.socket(socket.AF_UNIX) as client:
    client.settimeout(5)
    client.connect(path)
    request = {"jsonrpc": "2.0", "id": 1, "method": "devices.list"}
    client.sendall((json.dumps(request) + "\n").encode())
    with client.makefile("rb") as replies:
        for line in replies:
            reply = json.loads(line)
            if reply.get("id") != 1:
                continue
            if "error" in reply:
                raise SystemExit(reply["error"]["message"])
            for device in reply.get("result") or []:
                print(device["id"], device["name"], device["connection"])
            break
        else:
            raise SystemExit("The service closed the connection.")
```

Normal IPC output is local app data. Use `jabridge debug` for a report designed
for public sharing.

## How messages work

The private socket is normally `$XDG_RUNTIME_DIR/jabridge.sock`.
`JABRIDGE_SOCKET` can select a different one. Do not expose it to other users
or the network: connected clients can change settings.

Each message is one JSON object followed by a newline, using JSON-RPC 2.0.
Read until a complete line arrives. One socket read is not one message.
Give each request a different `id` and match replies by that ID.

```json
{"jsonrpc":"2.0","id":1,"method":"service.ping"}
{"jsonrpc":"2.0","id":2,"method":"service.capabilities"}
{"jsonrpc":"2.0","id":3,"method":"subscribe"}
{"jsonrpc":"2.0","id":4,"method":"devices.list"}
{"jsonrpc":"2.0","id":5,"method":"settings.list","params":{"device":"headset"}}
```

Subscribe and wait for its reply before loading the device snapshot.
Notifications have a `method` and no request ID. They can arrive between replies.
On a notification, refresh the relevant state. On disconnect, reconnect,
subscribe again and reload state. Ping about every 15 seconds while watching.

Events can be dropped under load. Periodically refresh state too.
The stream is not a complete history of every physical button press.

## Useful methods

| What you need | Method |
| --- | --- |
| Available methods and events | `service.capabilities` |
| Devices and current selection | `devices.list` |
| Battery or installed firmware | `device.battery`, `device.firmware` |
| Busylight mode and live call status | `device.busylight` |
| Base station clock read and sync | `device.clock`, `device.sync_clock` |
| Settings and allowed choices | `settings.list` |
| Remembered devices | `bt.list` |
| Speakers, microphones and sound | `sound.list` |
| Button-control status | `buttons.status` |

For supported Link 370, Link 380, and Link 390 dongles, `bt.search` starts a 20 second discovery scan.
Read `bt.search.status` for its state, results and opaque `session` token.
Use `bt.search.stop` to cancel. To connect a selected result, send its `index`
and that same `session` to `bt.search.connect`. A previous search's token is
rejected. Connecting is a user-requested device write; merely listing results
does not pair anything. A timed-out scan is not reported as a successful empty
search. Search support on other dongle models is not implied. Full pairing
controls (list reads, search, fresh pairing, remembered connect, disconnect,
and forget) cover Link 370 (`0b0e:245d`, `0b0e:245e`, `0b0e:24ae`), Link 380
(`0b0e:24c7`, `0b0e:24c8`, `0b0e:24c9`, `0b0e:24ca`, `0b0e:24e9`), and Link 390
(`0b0e:2e50`, `0b0e:2e51`, `0b0e:2e56`, `0b0e:2e57`).
`devices.list` includes the optional boolean `searchConnect` for the effective
service permission. For newer PIDs (`245d`, `24ae`, `24c9`, `24ca`, `24e9`,
`2e50`, `2e51`, and `2e56`), the client requires this permission, including
when connected to an older service; a false or missing value keeps search
hidden. This field is a policy result, not a hardware test claim. The service
still checks every connect request, regardless of client flags.
See [hardware testing](HARDWARE_TESTING.md#link-390-pairing-and-dongle-write-test).

Events include `device.attached`, `device.detached`, `device.battery.update`,
`device.pairing.update`, `device.button`, `device.signal` and `sound.changed`.
Check the running service's capability reply. Not every model emits every event.

## Changes need a user action

Read settings before offering edits. Show the returned choices and check whether
the setting is writable. Some settings have several choices or accept text.

Settings may include `group` and `help` text. The optional `requiresRestart`
field is Jabra model data: `true` warns that saving restarts the device,
`false` means the exact known firmware profile says no restart, and an omitted
field means unknown. It does not grant permission to write. The existing
`mayRestart` flag is a separate configuration-mode warning and keeps its
meaning; a catalog `false` must not suppress it. Clients should show a restart
notice before saving, even for a simple on/off setting.

Selection is shared by clients. `device.select` takes an `id` from
`devices.list`. Numeric IDs can be reused after reconnects, so track `instance`
too and refresh an editor when the device changes.

For a settings editor, send the complete `target` and old value as `previous`
from `settings.list` to `settings.set`, with `device`, `key` and the new `value`.
The service can then reject an edit if the device or setting has changed.
Do not invent targets or reuse stale ones. Catalog settings loaded through
Jabra's published property definitions use the same `settings.list` and
`settings.set` methods, becoming writable when the setting passes safety checks
and answers a live read on exact or fallback firmware profiles.

`device.busylight` reads the current busylight state when called without
`mode`, or switches mode when `params` includes `"mode": "auto"|"on"|"off"`.
It works out of the box without any experimental flag and returns `mode`,
`active`, `on`, `inCall`, and optional `app`. Switching to `auto` immediately
syncs the headset light to the active call state, and graceful daemon shutdown
turns off a busylight left on by the service.

`device.clock` reads the internal clock of a supported USB base station (such as
Engage 75 or Engage 75 SE), accepting an optional numeric `id`. `device.sync_clock`
verifies the answering address (`3` then `1`) with a read first, writes local
computer time to that address, and reads back to confirm within 5 seconds. Check
`service.capabilities` for `device.clock` and `device.sync_clock`.

Sound changes take the complete `target` from `sound.list`. Use `sound.volume`
with `percent` from 0 to 100; `sound.mute` with `mode` on, off or toggle;
`sound.default`; or `sound.mode` with `mode` music or calls.
Music mode can remove the microphone until calls mode is restored.
PipeWire mute is not necessarily the headset's or meeting app's mute.

`sound.recover` takes an output `target` from `sound.list`. It is an explicit,
experimental recovery command for Evolve2 30 SE over USB. It briefly opens that
headset's microphone, discards capture, sends Suspend and Start to playback,
then closes its capture stream. Calls, existing capture, changed identities and
unsupported models are rejected. Profiles, volume, mute and defaults are not
changed. A result with `sequenceCompleted` and `captureStopped` confirms the
sequence and cleanup, not audible sound. Do not call it during discovery or
automatically when a headset connects.

Check errors and returned state. A timeout does not mean a write did nothing.
Read again before retrying. Never automatically repeat resets or firmware writes.

## Limits

The TUI and ordinary device commands use the running service. Sound commands
use IPC. Some standalone and firmware commands still use coordinated direct
access. Firmware installation is a separate exclusive workflow, not an IPC
method. Do not open HID devices beside the service or bypass install checks.

Native settings over direct system Bluetooth are not implemented. USB and a
headset connected through a Jabra Link dongle are different paths. PipeWire may
still expose Bluetooth audio controls.

Field details are in `daemon/ipc/handler.go` and `daemon/ipc/capabilities.go`
in the matching release source.

### Direct headset volume

`device.volume` requires `target` with the selected device's `id`, `instance`
and `topology`, as returned by `devices.list`. Supply integer `percent` from
0 through 100 to request a level. The response contains `percent` and the signed USB `code`.
A write response acknowledges the request, not immediate persistent readback.

This covers the profiled direct USB Evolve2 30 SE variants, firmware 1.11.0,
with their expected USB Audio 1 playback paths. It is serialized with device
selection and settings changes. No PipeWire volume request is issued. Firmware-generated volume keys are not
suppressed, so a desktop may still react to a volume key at an internal limit.

`device.volume.info` takes the same captured `target` and returns per-model,
per-firmware, per-connection capabilities. It reads metadata only. `read` is
`saved` or `unavailable`; `setPercent` describes percentage writes. An
unsupported combination includes a `reason`. Service method availability alone
does not authorize volume changes for every connected device.

`device.volume.get` takes only `target`. Its result adds `source: "saved"` to
`percent` and `code`. This is the firmware's saved USB value, not a live playback
reading or proof that a preceding write has been saved. GET_CUR can initialize
firmware host-volume handling, so this method is serialized with mutations and
is never included in automatic diagnostic reads.

The profile registry includes the four original 1.11.0 USB layouts for 0e36,
0e37, 0e38 and 0e39. Each layout has its own channel count and output-terminal
type. Dongle connections require a separately verified headset command; a
dongle's own USB audio controls do not authorize this direct headset route.

### Setting support evidence

`settings.list` may include an optional `support` object with `state`, `sources`
and `reason`. The state is `available`, `read-only` or `unavailable`. Available
means the existing write checks allow editing; it does not promise physical
validation of every choice. Sources distinguish `model-catalog`,
`exact-firmware-profile`, `device-read`, `hardware-report` and
`property-definition`. Older clients can
ignore this additive field. A successful current-value read is not proof that
all values or combinations work. The same constrained choices apply to
`settings.set`, the command line and the menu.

Equalizer bands, noise button cycle, and power saving are editable by default
when the model data and current device reply match, offering all multi mode
noise cycle subsets of two or more modes while keeping dongle route
verification active.
`settings.list` reports `editable` and a reason when a control cannot change.
Unknown structured codecs remain blocked by the service, including requests
for the current value. Client flags cannot grant permission. `available`
describes software support, not physical qualification of every choice.

Supported Link dongles (Link 370, Link 380, Link 390, and Link 400) expose their
answering dongle settings under `dongle`, including `preferred-connection-mode`,
`computer-audio`, `wireless-range`, `softphone-integration`, `headset-ringer`,
and `bluetooth-radio`. Link 390 (`2e50`, `2e51`, `2e56`, and `2e57`) uses the
verified Link 390 configuration flow whenever live model catalog data matches
the dongle variant and firmware.

Link 390 configuration changes can restart the USB attachment. Allow 90 seconds
for `settings.set` and `settings.list`. A successful configuration change returns
the verified setting and its current target directly. Do not automatically retry
failed writes: an unknown result may mean the setting changed but verification
could not finish. `mayRestart` marks range and softphone integration changes.

### Bound Link 390 reset

`devices.list` includes `boundReset` only when the selected device is eligible.
It is a UI hint; the server checks its current instance and attachment again.
All four Link 390 USB IDs (`2e50`, `2e51`, `2e56`, and `2e57`) with a valid
live variant, firmware, serial, and USB attachment generation use this route.

```json
{"jsonrpc":"2.0","id":1,"method":"device.reset.bound","params":{"confirm":"RESET_LINK390_DONGLE","target":{"id":7,"instance":"<32 hex characters>","topology":""}}}
```

Allow 90 seconds for the reply. This is serialized with other mutations and
sends one reset without retry. The result includes `outcome`, `attempted`,
`reconnected`, `message`, and separate `checks`. Outcomes are `refused`,
`rejected`, `unknown`, `requested`, and `restart-verified`. A lost ACK remains
unknown even when the device returns. A verified restart does not prove erased
pairings or defaults. Check states are `pass`, `differs`, `not-proven`, and
`unavailable`; partial pairing reads never pass.

Stop calls and audio before requesting reset. Settings may return to defaults,
headsets may need pairing again, and an address only record can remain. Read
state before retrying an uncertain result; the current generation cannot be
reset twice by the same service. `device.reset` covers Link 370 (`245d`,
`245e`, `24ae`) and Link 380 (`24c7`, `24c8`, `24c9`, `24ca`, `24e9`) with the
existing confirmation string.

## DECT component check

`diagnostics.dect_components` accepts `{"id": 0}` for a registered, directly
connected Sitel DECT runtime base (Engage 75/75 SE, Engage 65/65 SE, Engage 45
SE, Pro 9450 and Pro 920/930) and returns `DiagnosticCheck[]` (`feature`,
`state`, `detail`). It is advertised in `service.capabilities.reads`. The service
wrapper forwards this optional interface. Unsupported IDs, dongles, wireless
children and the bootloader are refused before management I/O.

The service owns a fresh USB binding and exclusive port lease. Busy requests
return a BUSY observation without querying the device; a changed registry
instance, attachment or available serial discards the result. Only fixed
class-2 identity queries are permitted. No serial values, raw packets, mode
changes, bootloader entry, recovery records or firmware transfers are exposed.
Per-query and total budgets are 3 and 25 seconds, after at most 5 seconds waiting
for port ownership. One attempt can pass even if a later installer attempt
fails; diagnostic results are never cached as installation authorization.
Additional observations describe headset presence from its existing version
reply and list later identity blockers. These reuse collected replies, disclose
no serials, add no queries and do not change the installer's verdict.

An older service does not advertise the method and returns method-not-found if
called. Candidate clients require matching versions, check capabilities, and
print NOT TESTED when the matching service is unavailable. Other IPC methods,
clients and automatic discovery keep their existing behavior.

### Opt-in runtime image information

`diagnostics.dect_image_info` accepts only `{"id": 0}` and returns
`DiagnosticCheck[]`. It is advertised separately in `service.capabilities.reads`.
This operation uses a dedicated connection and requires a future
`deadline_unix_nano` integer in the JSON-RPC request envelope, outside `params`.
The Go client uses `DialPeer` and `CallScoped`; the connection closes after the
result or cancellation. The deadline reaches device ownership and core reads.
EOF or an unexpected extra request cancels the inspection. The service also
caps the complete operation at 30 seconds. Legacy methods keep their existing
connection behavior and request format.
It covers registered direct non-legacy Sitel DECT runtime bases (Engage 75/75
SE, Engage 65/65 SE and Engage 45 SE; legacy Pro 9xx and boot PIDs are
rejected). Busy or stale requests send no extra device queries. It uses the
same fresh binding and port ownership as the component check, with a 25-second
service budget.

Only class 15/opcode 0, with no arguments, is sent once to each valid endpoint
for the base profile (base `1` and headset `10`, plus display `3` on Engage
75/75 SE). The normal management connection is used; there are no mode changes,
HP setup, boot commands, target selection, flash or recovery writes. Results
describe measured image information or unavailable/unrecognized replies. An
image ID is not a runtime PID or update approval. No other method, installer
decision or ordinary debug query is changed.

The client opts in with `debug --dect-image-info` and requires a matching
candidate service advertising this method. Older services are NOT TESTED; no
fallback request or direct client-side hardware opening is attempted. Physical
runtime support on firmware `4.4.1` is unknown until the test is run.
