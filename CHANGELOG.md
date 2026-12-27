# Changelog

## 1.13.0 (2026-12-27)

Unlock Bluetooth dongle pairing, settings, and reset controls across Link 370,
Link 380, and Link 390 families, remove remaining user opt in environment gates
for Engage 45 SE, Perform headsets, CSR17 voice languages, and normal dongle
pairing, add privacy safe Recorded device action evidence to `jabridge debug`
and `jabridge history` (#115), and accept verified DECT base USB serial changes
during post restart completion (#116, related to #68).

Enable pairing list reads, Bluetooth search, fresh pairing, remembered device
connect, disconnect, and forget, and reset across Link 370 (`0b0e:245d`,
`0b0e:245e`, `0b0e:24ae`), Link 380 (`0b0e:24c7`, `0b0e:24c8`, `0b0e:24c9`,
`0b0e:24ca`, `0b0e:24e9`), and Link 390 (`0b0e:2e50`, `0b0e:2e51`, `0b0e:2e56`,
`0b0e:2e57`) while keeping non Bluetooth, DECT, and legacy dongles disabled
(#115). Remove hardcoded Link 390 variant and firmware locks from dongle
configuration, settings, and bound reset flows while keeping live USB identity,
serial, generation, port control, exact catalog matching, and readback checks
intact. Remove artificial locks on noise cycle masks and voice language reads,
and fix `hidrawConn.read` so buffered `POLLIN` acknowledgement bytes are read
before treating `POLLHUP` as a failure during fast device restarts.

Remove remaining user opt in environment gates so Engage 45 SE (`0b0e:1125`)
vendor DECT updates, Perform 45 SE, 55, and 75 (`0b0e:2e58`, `0b0e:2e62`,
`0b0e:2e68`) single file CSR7 firmware updates, CSR17 voice language pack
installs, and normal supported dongle pairing work by default while preserving
hardware write authorization, target PID checks, official checksums, protocol
checks, typed confirmation, and recovery records (#115). Add a privacy safe
Recorded device action evidence summary of the latest 16 pairing, reset,
firmware, and voice language outcomes to `jabridge debug` and
`jabridge history` without MAC addresses, device names, serial numbers, or raw
payloads (#115).

Accept a changed non empty DECT base USB descriptor serial string only during
verified post restart completion (`booting-runtime`) once all target versions
match (and Engage 75 settings are verified), matching real Engage 65 `3.4.1` to
`5.19.3` hardware behavior reported on #68 (#116). Record an optional privacy
safe `baseIdentityWithoutSerialSha256` digest for base PID, USB port, and base
variant while keeping strict pre flash, incomplete recovery, USB port, runtime
PID, docked headset, child controller, and region checks fail closed, and allow
resuming older `booting-runtime` recovery records on already updated units so
stale `firmware-recovery.json` files clear cleanly.

## 1.12.1 (2026-12-27)

Enable Link 390 `0b0e:2e50` and `0b0e:2e51` dual mode Bluetooth pairing (#113),
enable default firmware updates for Link 390 dongles and Engage 65 headsets
with DECT empty USB serial fallback and clearer opt in wording (#112), and add
privacy safe firmware stage history and structured error codes in debug reports
(#110).

Enable Link 390 USB IDs `0b0e:2e50` and `0b0e:2e51` for pairing list reads,
bound dual mode Bluetooth search, and fresh headset pairing by default matching
`0b0e:2e56` (#113, related to #111). Keep remembered device connect,
disconnect, and forget, and factory reset disabled, gate TUI visibility on the
daemon's advertised `searchConnect` permission, and add explicit diagnostic
policy text and `jabridge models` entries for both USB IDs.

Enable Link 390 monolithic Protocol 7 firmware updates (`0b0e:2e50`,
`0b0e:2e51`, `0b0e:2e56`, and `0b0e:2e57`) by default without an environment
variable after physical updates on both `0b0e:2e56` (`3.0.13` to `3.2.0`) and
`0b0e:2e50` (`04-0F`, `1.4.6` to `3.3.16`, #111) while keeping official release
matching, live checks, confirmation, and recovery guards intact (#112). Enable
the vendor DECT firmware update sequence by default for Engage 65 and Engage 65
SE after physical verification on an Engage 65 Convertible (`0b0e:1123`,
`3.4.1` to `5.19.3`, sound prompts `1.7.7` to `5.17.1`, #68) while keeping
Engage 45 SE behind `JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE=I_ACCEPT_UNTESTED_FIRMWARE`.
Fall back to the GNP `0x01` base serial read in `identifyDECT` when sysfs
reports a transiently empty USB serial during DECT recovery or post restart
checks, failing closed with `identity-changed` on mismatch or missing serial,
and clarify the Perform headset CSR7 opt in message from `a test build requires`
to `enabling it requires` (#112).

Record privacy safe stage level firmware history (`sitel-*` and `csr-*`) and
strictly allowlisted structured error codes (`not-docked`, `device-busy`,
`recovery-required`, `version-mismatch`, `identity-changed`, `opt-in-required`,
and `verify-failed`) across Sitel DECT and CSR OTA updates so `jabridge debug`
pinpoints the failing stage and reason without leaking free text errors, file
paths, or serial numbers while keeping history counts bounded (#110).

## 1.12.0 (2026-12-22)

Make PipeWire monitoring event driven even when a headset is connected, add
multi hop call detection across audio filters and virtual devices, and harden
automatic busylight control (#108).

Keep idle PipeWire safety refreshes at 30 seconds even with a connected headset
while waking through 50 ms coalesced `pactl subscribe` events capped at 5 Hz
(#108). Guard the startup subscription handshake atomically, keep the
`play-pause` music button quiet window fail closed and anchored to
`snapshot.Time`, and run graph callbacks before slow volume reads so call state
updates without waiting on `wpctl`.

Detect calls across multi hop PipeWire audio filters and virtual devices such
as `EasyEffects`, `RNNoise`, `filter-chain`, `echo-cancel`, and `loopback`
using bounded cycle safe BFS and isolated `node.link-group` hops (#108).
Support virtual sink monitors while rejecting hardware sink monitor loopbacks,
enforce provenance guards on virtual sources, and parse optional PipeWire JSON
fields flexibly while scoping malformed node errors to Jabra audio nodes.

Add a 4 second call end holdoff debounce to automatic busylight so brief audio
gaps do not flicker the LED, keep busylight status reads non blocking during
HID writes, clear stale lit headsets when switching devices or shutting down,
resync busylight state after wireless headset power cycles, and retry failed
writes with independent per target exponential backoff (#108). Rank Case B
capture and playback call matching using client, process, app family, engine
family, and communication role signals with expanded Linux VoIP and Flatpak
`application.id` support.

## 1.11.1 (2026-12-21)

Reduce idle CPU and battery usage when only a Jabra Link dongle is connected
without an active headset or audio stream (#106, contributed by `@vstoms`).

Subscribe to PulseAudio and PipeWire audio events through `pactl subscribe` so
idle audio monitoring slows `pw-dump` and `wpctl` refreshes from every 2
seconds to every 30 seconds while waking immediately for playback, calls,
external volume changes, connected headsets, Bluetooth audio, omitted nodes,
and enabled `play-pause` music buttons (#106). Set `Pdeathsig` cleanup on the
watcher process, stop permanently if `pactl` is missing, and fall back to 2
second polling with automatic 30 second reconnect retries if `pipewire-pulse`
restarts. When enabling `play-pause` buttons from idle, run a bounded 3.5
second sound refresh so the microphone quiet guard is fresh right away without
waiting for the next poll tick.

Slow idle dongle pairing database reads from every 2 seconds to every 20
seconds while keeping 2 second wireless headset discovery probes active (#106).
Fetch battery and pairing updates on the same tick a wireless headset powers on
without probing address 4 twice, trigger an immediate full refresh on headset
detach, `device.select`, Link 380 and 390 reset, late dongle discovery, and
bound search pairing, and skip duplicate `hidraw` and Linux power supply
lookups for already known USB devices. Add deterministic unit and integration
tests covering idle polling transitions, USB lookup skipping, watch reconnect
and client event filtering, and immediate music button activation.

## 1.11.0 (2026-12-16)

Add shell and script dongle pairing commands under `jabridge ipc bt` (#100,
#101, contributed by `@tareko`), publish a Link dongle pairing guide in
`docs/PAIRING.md` (#102, contributed by `@tareko`), and tighten IPC CLI
validation, timeouts, docs, and Bash completion (#103).

Expose the service's dongle pairing search through `jabridge ipc bt search`,
`jabridge ipc bt status`, `jabridge ipc bt stop`, and
`jabridge ipc bt connect INDEX SESSION` (#101, #103). Parse `ipc bt connect`
and `ipc select` indices strictly in base 10, give `bt.search`,
`bt.search.stop`, and `device.select` a 15 second timeout matching the TUI
while keeping pairing writes at 45 seconds and `device.reset.bound` at 90
seconds, allow `jabridge ipc bt --help` without a running service, update
`ipc --help`, `jabridge --help`, `settings` device errors, and `jabridge models`
(adding Link 370 `0b0e:245e`), and add mutex safe IPC unit and socket tests.

Add a dedicated Link dongle pairing guide in `docs/PAIRING.md` linked from
`README.md`, `docs/USAGE.md`, and `docs/IPC.md` (#102, #103), covering
supported Link 370 (`0b0e:245e`), Link 380, and Link 390 dongles, starting the
service before checking `jabridge ipc devices`, Evolve pairing switches and
multipoint BlueZ pairing notes, reviewing debug reports before sharing, and
driving pairing from the shell with `jabridge ipc bt` or directly over the
socket (`bt.search`, `bt.search.status`, `bt.search.stop`, and
`bt.search.connect`).

Expand Bash completion in `internal/completion/jabridge.bash` (#101, #103) to
cover `ipc bt` (`search`, `status`, `stop`, `connect`, `--help`), `--daemon`,
`models`, `busylight --json`, `clock --json`, `headset volume --help`,
`debug --buttons=false`, `buttons --seconds`, `settings set camera.` keys and
choices, `sound microphone`, `firmware check`, `detect`, `version`, and
`download --out` directory completion, plus extra argument guards and 22 live
Bash completion regression tests.

## 1.10.5 (2026-12-15)

Fix direct USB Evolve2 firmware footer write timeouts (#98, fixes #97, thanks
to `@MarkTr`) and add an opt in vendor DECT firmware update path for Engage 65
and Engage 45 SE (#83, contributed by `@DigitalCyberSoft`, for testing on #68).

Retry CSR OTA `hidraw` chunk writes up to 3 times with a 100 ms pause strictly
when Linux returns `ETIMEDOUT`, giving slow footer partition writes about a 20
second window across the 5 second kernel `hidraw` write timeout. Non timeout
errors still fail immediately, and `verifyStatus`, `writeSoftwareVersion`,
`writeDfuFromSquif`, and post reboot version checks remain mandatory (#98).

Add an opt in Engage 65 and Engage 45 SE vendor DECT update path behind
`JABRIDGE_ENABLE_ENGAGE65_VENDOR_SEQUENCE=I_ACCEPT_UNTESTED_FIRMWARE`, aligning
the 6 byte boot entry payload, dock checks, and busy checks with the Engage 75
sequence, with full off and on unit tests and no default behavior change (#83).

## 1.10.4 (2026-12-12)

Fix PanaCast 20 config mode readback timeouts after camera reboot (Discussion
#69, thanks to `@Frupla`), add opt in single file firmware support for Perform
45 SE, 55, and 75 (#92, contributed by `@DigitalCyberSoft`), and finish
Protocol 17 restart and Pro 920/930 base restart fixes (#90).

Extend dynamic config mode readback to use a shared 55 second elapsed time
deadline covering both USB reattachment and GNP readback so cameras like the
PanaCast 20 that reboot internally for 30 to 45 seconds finish saving cleanly
in both the CLI and TUI.

Add an opt in single file Protocol 7 firmware update path for Perform 45 SE,
55, and 75 (`0b0e:2e62`, `0b0e:2e68`, `0b0e:2e58`) behind
`JABRIDGE_ENABLE_CSR7_HEADSET_FIRMWARE=I_ACCEPT_UNTESTED_FIRMWARE`, with
dedicated recovery phases, address 8 identification, preflight and manifest
routing, and full unit tests (#92).

Match Jabra's `SendGNPRebootCommand` on Protocol 17 firmware and voice language
updates so valid 1 byte non 1 or explicit NAK `0x0d/0x11` reads still send
`0x0d/0x12` while malformed payloads are rejected, and restart Pro 920 and 930
headset address 10 then base address 1 matching Jabra's `FwuBootNormal`
sequence (#90).

## 1.10.3 (2026-12-10)

Improve PanaCast 20 camera control discovery (Discussion #69, thanks to
`@Frupla`) and land 11 firmware updater fixes and 5 protocol fixes across
Engage, Evolve2, Evolve3, Speak2, PanaCast, and USB DFU models (#84, #85, #86,
#87, #88, #89, #90, #91, #93, #94, #95, #96, contributed by
`@DigitalCyberSoft`).

Fix PanaCast 20 camera control scanning and CLI access (Discussion #69). Probe
all default address camera controls before secondary lens address 2 controls,
isolate transport failure breakers per address so dead address 2 timeouts stop
after 1 attempt instead of hiding four remaining PanaCast 20 settings, apply
the same per address breaker in `jabridge debug`, and accept `camera.` as a
CLI selector prefix alongside `headset.`.

Ship 11 hardened firmware fixes with new unit tests (#84, #85, #86, #87, #88,
#89, #91, #93, #94, #95, #96): show the Evolve2 Deskstand in `firmware status`,
`download`, and `verify`; drop the scary recovery wording when Engage 75 is
already up to date; allow Engage 40 and 50 II sound prompts with older
versions; send computed image CRCs on Speak2 40 and 55 with strict normal vs
half swapped order validation; honor package `maxPreloadCount` (`1..10`) on
Evolve2 75; retry slow USB DFU `GETSTATUS` timeouts after every block; give
Evolve3 flash erase 60s; drop the 30 minute total timeout on wireless Engage
55 updates while keeping every step bounded; resend DECT headset mode switch
up to 60s (10s per request, keeping legacy Pro models single send); read
`0x0d/0x11` safely before PanaCast 20 restart; and allow PanaCast 40 VBS and
U30 packages over 2 GiB with a memory headroom check before snapshotting.

Fix five protocol mismatches flagged in #90: stream 52 byte blocks on 64 byte
HID reports for Protocol 7 CSR updates, query wireless Engage 55 headset
firmware in mode 3 and sound prompts in mode 1, accept full or 16 bit wrapped
Evolve3 progress indexes past block 65,540, include the 2 byte language ID in
Evolve3 `OtaOpWriteFwVersion` writes, and stop waiting for an extra final
progress event on Protocol 17 voice packs.

## 1.10.2 (2026-12-09)

Fix real hardware firmware updates for the Jabra Engage 75 Stereo MS
(`0b0e:1113`) and the Jabra Evolve2 85 Charging Deskstand (`0b0e:c0df`),
contributed by `@DigitalCyberSoft` (#80, #81, #82).

Fix Engage 75 firmware updates on real hardware (#80, #82). Jabridge now runs
the Engage 75 vendor update handshake, removes the wrong `5.7.1` minimum base
version floor, and compares both base and headset versions before saying there
is nothing to update. Extra protocol safety guards keep the 64 KB sector
override on the base only, check USB serial identity after restart, tighten HP
frame and ACK validation, guard sector ownership across nested flash areas, and
add 11 new unit test suites.

Fix Evolve2 85 Charging Deskstand firmware updates (#81). The Deskstand
firmware `.hex` package contains a full flash image including the bootloader
and trailing words outside the writable area. Jabridge now writes only the
segments inside the loader's advertised area for the Evolve2 Deskstand
(`0b0e:c0de`), refuses any segment that crosses an area boundary or overflows
32 bit address space, keeps all other devices untouched, and adds 6 new unit
test suites.

## 1.10.1 (2026-12-09)

Fix a false error message after USB firmware updates on CSR headsets like the
Evolve2 85 (#79, contributed by `@DigitalCyberSoft`).

When a headset reboots after a firmware update and Linux blocks access to the
new USB hidraw node, Jabridge now keeps the real permission error and tells you
to run `jabridge setup` and reconnect USB instead of falsely saying the device
did not reboot or had no management interface.

Save the commit state and USB attachment fingerprint right before sending the
final commit command. If you fix USB permissions and run the same install
command again, Jabridge checks the installed firmware version first. When the
new firmware is already on the headset, it clears the recovery record and exits
cleanly without flashing the headset a second time.

## 1.10.0 (2026-12-09)

Fix five firmware flashing protocol bugs, unlock full dynamic read and write
settings across headsets, dongles, and cameras, make automatic busylight
control work out of the box with broader PipeWire call detection, harden
Evolve2 30 SE sound recovery, improve `jabridge debug`, and add hardware tested
Link 370 `0b0e:245e` pairing support.

Fix Sitel DECT firmware flashing blockers on Engage 75, Engage 75 SE, and
Engage 65 (#62, #68) so normal mode no longer stops when the headset or display
rejects optional identity queries, while keeping full 32 bit chip `DeviceId`
and `.hex` verification in bootloader mode before any erase. Support direct
bootloader flashing for Sitel DECT bases already in update mode, scope the
`4096` to `65536` zero version sector override to the base (`address == 1`)
only, accept truncated `0x400` length headset HP replies cleanly (including
`op 1` trimming), and share one rolling FWU sequence counter (`1..255`) across
all Sitel endpoints including `sitelSPI`. Fix Protocol 17 split image firmware
staging on Evolve3 45 and Evolve3 65 where firmware and language tunepacks
share partition `0` with distinct versions, expand Evolve3 voice language
support to all 12 Protocol 17 USB IDs (`0x2549..0x2554`), and add missing
Protocol 1, Protocol 4, and Protocol 18 USB IDs from `DeviceInfo.xml v2.1.1`
along with matching `70-jabridge.rules` entries.

Unlock dynamic read and write settings across all supported devices, including
PanaCast 20 discovered camera properties (allowing Intelligent Zoom to be
turned off via `runtimeZoomMode` and `zoomModeInConfigMode`, #69), all dongles
(Link 370, 380, 390, and 400), non exact firmware profiles, configuration mode
writes (`0x0d/0x11` through `0x0d/0x12` with reconnect and readback retry),
two command camera defaults (`0x26/...` plus `0x13/0xa5`), string settings
capped safely to GNP payload limits, wire bounded integers, Engage 75
`reverse-stereo`, and multi mode `noise-cycle` choices. Keep live read before
write and readback checks on every write, and keep destructive flash, factory
reset, reboot, admin, PIN, certificate, network, calibration, `hidDevice`,
`usbDeviceType`, and `communicationProtocol` writes blocked.

Enable automatic busylight control out of the box without any experimental
environment variable. Target the selected headset deterministically on its real
GNP address (`0x04` over a dongle, `0x08` over USB, `0x01` on a dongle or base)
using Jabra's `busyStatePresence` command (`0x12/0x08` `[busy, 0x01]`) with
readback check and legacy `0x04/0x22` fallback. Sync `auto` mode immediately on
mode changes, turn off an active busylight when the daemon stops, add
`jabridge busylight [auto|on|off|status] [--json]` plus the **Busylight** TUI
screen, and expand PipeWire call detection across `AppName`, `ProcessBinary`,
and `NodeName` for `WEBRTC VoiceEngine`, Brave, Edge, Vivaldi, LibreWolf, Zen,
Vesktop, Telegram, Mumble, Jitsi, and desk microphone plus Jabra playback calls.

Add Link 370 (`0b0e:245e`) pairing list reads, Find headset search, fresh
pairing, remembered device connect and disconnect, and hardware validated
`auto-pairing` based on testing by `@tiagoslucas` (#77) with Evolve2 65 Flex
and Evolve 75, while keeping forgetting remembered devices and factory reset
off until tested.

Harden Evolve2 30 SE PipeWire sound recovery (#44) with `LC_ALL=C` and
`PIPEWIRE_DEBUG=0` on `pw-cli`, structured `stderr` error checks and `stdout`
POD dispatch checks, `--channel-map MONO` with graceful `SIGTERM` capture stop,
empty `node.name` stream guards, `20s` recovery and `5s` cleanup timeouts, and
`SoundNode.Recoverable` TUI gating.

Improve `jabridge debug` with the embedded `Property definitions: v14.8.0`
header, dynamic `propdefs` profile mappings, `NOT COVERED` skip reasons,
redaction of dynamic string values and IPv4/IPv6/mobile device fields, clean
GNP NAK handling in the diagnostic failure breaker, dongle choice checks, and
direct bootloader mode detection for Sitel DECT bases.

## 1.9.1 (2026-12-09)

Upgrade the terminal menu with a guided numeric setting editor, faster list
navigation and filtering, audio recovery, and new operational screens.

Add an integer numeric editor in the terminal menu for bounded catalog
properties and direct numeric settings. Numeric fields display their valid
range, step by `1` with `↑`/`↓` and by `5` with `Shift+↑`/`Shift+↓` or
`PgUp`/`PgDn`, clamp at bounds, and validate inline before sending any write.
Expose `numeric`, `has_bounds`, `min`, and `max` on `ipc.SettingInfo`, in
`jabridge settings --json`, and in `jabridge settings` plain output, and carry
them through IPC into the TUI editor and in place setting readback.

Add live settings search with `/` (and `Esc` to clear) on both Dongle and
device settings screens, plus `j`/`k`, `PgUp`/`PgDn`, `Home`, and `End`
navigation across lists and instant in place updates after `settings.set` and
base clock sync without forcing a full reload. Also fix multi dongle pairing
list attachment to select the active dongle deterministically, cache
`service.capabilities` per IPC session, show the device firmware version in
settings headers, and protect the Dongle settings factory reset footer from
list overlap.

Add **Buttons**, **Diagnostics**, and **Check for app update** screens to the
Home menu. **Buttons** shows detected HID media button sources and toggles
`play-pause` music control through the background service. **Diagnostics**
runs view only device checks and reports exact versus fallback catalog profile
status and editability without writing to hardware. **Check for app update**
runs the same verified release check and installer as `jabridge update` when
self updates are enabled.

Add **Recover audio** to the Sound controls screen for verified USB outputs,
wired directly to the `sound.recover` IPC handler with a clear warning that the
headset microphone opens briefly and captured audio is discarded. Refine Sound
volume editing with `1%` (`↑`/`↓`) and `5%` (`Shift+↑`/`Shift+↓`, `PgUp`/`PgDn`,
`+`/`-`) steps, and show accurate device kind and DECT base labels
(`Speakerphone`, `Camera`, `Base`, `Through base`) across the header, Home
menu, settings screens, and Switch device screen.

## 1.9.0 (2026-12-09)

Make catalog settings loaded from Jabra's published property definitions
(`internal/propdefs`) safely editable when your device matches an exact
firmware profile in Jabra's model catalog, covering 183 self bounded scalar
properties plus 14 catalog bounded integer properties. Every write verifies
exact firmware, reads the current register first, runs any required read modify
write bitmask patch, sends a single atomic GNP write on configuration class
`0x13` or video class `0x26`, checks the ACK, immediately reads back and
compares the value, and logs staged write evidence in local history. Config
mode, firmware, reset, pairing, admin, network, sensitive, and unvalidated
dongle writes stay strictly blocked. Also extends the unified dynamic engine
across multi chip GNP addresses `1` through `4` (bases, cameras, controllers,
and docked headsets) and adds a safe view only 8 property discovery probe for
USB Jabra cameras whose public catalog is empty, such as the PanaCast 20 (#69).

Add `jabridge clock` and `jabridge clock sync` (with `--json` support,
`device.clock` and `device.sync_clock` IPC methods, a **Base clock** sync row
in the TUI Headset settings screen, bash completion, and a view only diagnostic
probe) for Engage 75 and Engage 75 SE bases (#67). Clock sync probes address
`3` then address `1` with read only GNP `0x12/0x0b` before writing your
computer's local time to the verified address and immediately reading back to
confirm the clock within 5 seconds. Automatic sync on connect stays off by
default.

Enable Link 390 USB ID `0b0e:2e56` pairing list reads, dual mode search, and
fresh headset pairing by default without the old service start environment
variable after `@jumpingmushroom` reported successful pairing with an Evolve2
85 on `1.8.0` (#59). Remembered device changes, dongle settings writes, and
factory reset remain off, and `0b0e:2e50` and `0b0e:2e51` remain off.

Harden Engage 75 and Sitel DECT update checks (#62, #74). Accept 20 byte Sitel
device info replies carrying a 3 byte version triplet (such as `5.19.3` on
Engage 75 SE headsets at address `10`) without rewriting the reported `4096`
byte sector size, and show that version in `jabridge debug --dect-image-info`.
Raise DECT mode switch settle (`1s`), poll timeout (`3s`, above the `2s` link
ACK timer), and total window (`30s`) while retrying transient NAK replies
without resending `op=5`. Move live base loader continuity checks to stage
boundaries (`10s` probe) instead of per packet validation, add bounded settle
and polling when verifying headset return to Main mode, and add bounded
readiness retries for final runtime verification. Normal release builds still
keep Engage 75 firmware installation disabled.

Record `@njsecuro`'s Jabridge 1.8.0 Engage 75 SE hardware test results in
`docs/HARDWARE_TESTING.md` (#71).

## 1.8.0 (2026-12-06)

Fix Engage 75 and Engage 75 SE DECT base discovery, catalog matching, and
wireless headset reads (#71). Direct USB discovery now checks base address `1`
before display address `3`, looks up the `01-` headset catalog variant from the
docked or wireless headset (with a single variant fallback when undocked),
allows DECT bases as parents for wireless headset (`1149`) reads with extra
event skipping and longer address `4` timeouts, splits `smart-ringer` so
`baseSmartRingerEnabled` routes to base address `1` while `smartRingerEnabled`
stays on address `3`, and adds a view only `reverse-stereo` row at address `4`.
Also cleans up small items from #70 so Engage 50 II controller rows do not hide
line `0` ring settings, duplicate `AUDIO_BANDWIDTH` labels get clear names, and
property lookups guard nil comparisons and strict numeric parsing. These
changes have unit and replay tests; physical testing on Engage 75 SE hardware
is still needed.

Extend safe DECT component checks in `jabridge debug` and
`jabridge debug --dect-image-info` beyond Engage 75 (`1113`) to all recognized
Sitel DECT bases, including Engage 65 (`1123`) and Engage 75 SE (`1142`)
(#62, #68). Fix the Sitel mode switch polling loop so an idle timeout on an
early poll does not close the link or block the rest of the switch window,
retry the first handshake check without resending the mode switch command,
accept updated headset product IDs at address `10` after flashing, and report
the exact stage, phase, address, and opcode if a switch or transfer fails. The
Engage 75 update preview flow stays turned off in normal release builds.

Add an opt in pairing preview for Link 390 USB ID `0b0e:2e56` (#59), turned off
by default. Starting the daemon with
`JABRIDGE_ENABLE_LINK390_2E56_SEARCH_CONNECT=I_ACCEPT_UNTESTED_PAIRING` turns
on view only pairing list reads and fresh headset search and connect tied to
the original USB port; disconnect, forget, dongle settings writes, and factory
reset stay off. Normal runs stay unchanged while physical testing on `2e56`
hardware is still pending.

Settings that Jabra's device catalog lists without a custom row in Jabridge now
appear in the settings list as view only, read through Jabra's published
property definitions (`@gnaudio/jabra-properties-definition`, Apache 2.0,
embedded) (#70). Switches show as on or off rows, lists show only the catalog's
named choices, and whole numbers show as text; free text, structured values,
and anything that identifies the unit are never listed. Reads only ask the
device for info, status, and settings values plus the dongle computer audio
query; setup mode, pairing, reset, file, and firmware commands are never sent.
The debug report marks these properties as covered and shows the value it read.
Checked against Jabra's official SDK on real hardware: 33 of 33 matching values
on an Evolve2 75 (`24db`, firmware `1.11.7`) and 8 of 8 on a Link 390 (`2e51`,
firmware `1.3.0`), with replay tests in the test suite.

## 1.7.1 — 2026-11-12

Fix the firmware menu refusing an official shared package for Evolve2 65 Flex
MS (`2519`) because its manifest names the UC variant (`2517`). The menu now
uses the same checksum, model and protocol checks as the installer (#65).

Record the reported Link 380 and Evolve2 65 setup, including pairing, buttons,
playback and setting read-back, in the tested-device notes (#64).

## 1.7.0 — 2026-11-12

Add component diagnostics to debug reports, including a separate firmware-image
check. Reports identify which device query failed and avoid giving docking
advice when the headset is already answering.

Correct the experimental Engage 75 reconnect check when update mode omits the
USB serial number. Keep the original USB port and firmware-image checks, and
require the original serial when the base returns to normal. Report the exact
failed check instead of a generic reconnect error.

Allow an explicit new attempt after a fresh check of the original normal-mode
base, headset and firmware. Keep the earlier record and result file. Reject
attempts with existing transfer records, changed devices or later update stages.

The Engage 75 compatibility flow remains disabled in normal release builds.
The separate test download is opt-in; a physical firmware transfer is still
awaiting confirmation. This release does not claim that update has succeeded.

## 1.6.1 — 2026-11-02

Fix pairing being blocked by default on the recognized Link 380c USB ID
`0b0e:24c9` (#58). Pairing-list reads, Find headset and fresh pairing no longer
need a test option after a user reported successful pairing with an Evolve2 85.
The menu still respects the running service's permission when versions differ.
Remembered-device changes, dongle settings writes and reset stay off for this ID.

## 1.6.0 — 2026-11-02

Enable exact-model equalizer, noise-button cycle and power-saving controls
without the old preview flag. Add Link 390 wireless range, softphone integration
and headset ringer for `2e56`/`2e57`, variant `04-10`, firmware `3.2.0`.

Add a separate bound reset for Link 390 `2e57`, variant `04-10`, firmware `1.3.0`.
Pin confirmations and setting writes to the registered USB attachment. Verify
return on fresh handles, recover the registry and never replay uncertain writes.
Reset checks do not claim an empty pairing database. New control/recovery flows
have software tests; physical testing of this build is still needed.

Keep long device actions separate from TUI status polling so the menu does not
disconnect while waiting for a reply. Allow more time for pairing state checks.

Explain why pairing is disabled on unqualified Link 390 USB ID `2e56` (#59).

## 1.5.0 — 2026-10-31

Add a Link 380c preview for USB ID 0b0e:24c9 (#58), which was recognized but
could not use Find headset. Its list, Classic search and fresh pairing are off
by default. The separate daemon-start option enables this preview, tied to the
original USB device.
Remembered-device changes, dongle settings writes and reset stay blocked.
This variant still needs a physical test; 24ca and 24e9 are unchanged.

Keep the unconfirmed Link 390 0b0e:2e56 list and search off in this release.
Its firmware option is separate. Existing connected-headset status stays
available. Pairing writes and Link 390 reset remain disabled.

Show five equalizer band values for matching headset profiles. Equalizer,
noise button cycle and power saving are read-only by default. Their writes
require JABRIDGE_ENABLE_PREVIEW_SETTING_WRITES=I_ACCEPT_UNTESTED_SETTINGS on
the service. In that test mode, the menu and commands support half-dB values
within the headset's limits.
The menu shows the current level and supports 1 dB arrow steps or 0.5 dB with
Shift. Changing one band preserves the other bands and checks the full readback.
Unsupported layouts stay read-only. Overlapping changes to structured or masked
settings are blocked while another change is in progress.

Show a read-only Noise control button cycle setting for matching profiles.
In the explicit setting-test mode, use model data and the current device reply rather than guessing every mode
combination. The tested Evolve3 65 firmware 1.0.1 through Link 390 PID 2e56
firmware 3.2.0 offers the three cycles reported to work. Other setups offer the
full catalogued cycle and the current value. Unconfirmed new combinations are
blocked before writing; selecting the current value makes no change. Reopen
Settings if the dongle changes. Changes
keep the existing mode order and are checked by reading the setting back.
Bash suggests the full cycle; commands validate choices for the selected device.

Settings now carry separate evidence for model data, current reads and hardware
test reports through the menu and IPC. Discovery uses existing safe reads and
adds no background polling or guessed device commands.

Add a read-only Voice prompt language setting and a USB voice-language update
path for the matching Evolve3 65 profile. The Firmware menu offers the languages
in the verified official package and asks for confirmation before updating.
Only the selected voice pack is transferred; the main firmware stays unchanged.
Interrupted commits keep a recovery record and can only be checked by reading
the headset. This path is experimental and needs an explicit preview opt-in.

Read Power saving when the exact headset profile supports it. Changing it
requires the same separate setting-test option and device readback.

Keep the model's individual setting limits and language-pack requirements
when reading the available controls.

Fix doubled auto-sleep times in the menu and command line (#56). The choices
now run from 15 minutes to 8 hours, matching Jabra Plus. Bash completion uses
the same names. For example, `auto-sleep 30-min` now selects raw value 6 for
30 minutes; it previously selected raw value 3 for 15 minutes. The device
commands and catalog values are unchanged.

Prepare a Link 390 pairing fix for USB ID 0b0e:2e57. Search includes classic
Bluetooth and Bluetooth LE, keeps both choices visible, stops both searches
before pairing, and uses the connection type the user selected. Connection
checks stay bound to the original USB device. The Link 380 flow is unchanged.
A tester confirmed search and pairing without a USB replug after a reset with
Jabra Direct, on Link 390 2e57 firmware 1.3.0 and Evolve2 55 firmware 1.2.13.
The first empty search is unexplained. Jabridge's own reset stays disabled.

Add an experimental installer for the Link 390 single-file firmware format
reported in #54. It keeps the official checksum, device and protocol checks,
and stays off by default behind its own process-start opt-in. An interrupted
commit is checked by reading the installed version; it is never repeated
automatically. The real 3.2.0 package passed software simulation, including
transfer faults and process interruption. A tester reported a successful
3.2.0 installation and readback on Link 390 2e56; physical recovery remains
untested. File inspection now clearly distinguishes layout checks from
installation support. Link 390 factory reset remains disabled.

## 1.4.0 — 2026-10-25

Allow the Link 390 dongle with USB ID 0b0e:2e57 to use the pairing-list read,
headset search and search connect, remembered-device connect, disconnect and
forget, and the auto-pairing setting that were limited to two Link 380 USB IDs.
A Link 390 on firmware 1.3.0 was tested with an Evolve2 55: pairing-list reads,
search and connect, disconnect and reconnect, forget and re-pair, and an
auto-pairing write with read-back all succeeded. Factory reset completed and
re-enumerated the dongle, but the dongle needed a physical reconnect before it
would pair again, so factory reset keeps its Link 380-only allowlist. The
Bluetooth radio and softphone integration settings stay read-only on Link 390
until their writes are tested. The dongle pairing-mode command returned
success without pairing on this dongle. Other Link 390 USB IDs are added when
they are reported.

## 1.3.0 — 2026-10-23

Add a build-time option for distribution packagers to disable application
self-updates. Disabled builds skip startup checks and prompts, and the update
command directs users to their package manager. Official builds keep app
updates enabled by default. Device firmware updates are separate.

Add a build-time option for distribution packagers to disable setup. Disabled
builds refuse the setup command, stop offering it when device access is missing,
and no longer copy the executable, Bash completion or a user service into the
home folder from setup, the terminal menu or the service commands. They run the
packaged executable and leave device access rules and the service to the
package. Official builds keep setup enabled by default.

Package-managed menus keep using a matching service when its history folder is
read-only, without trying to replace the package's service unit.
Setup and service help direct packaged builds to their package manager.

## 1.2.1 — 2026-10-22

Fix USB DFU updates stopping while Linux is still granting access to the
restarted device. Retry only temporary node-open failures on the original USB
port, and use the device's advertised detach timeout.

Wait for pending download or finalization work before recovery. Retry final
status timeouts within the existing deadline without sending firmware blocks
again. A matching installed version is still required after restart.

Keep the full firmware error and recovery instructions visible in the terminal
after a menu-launched installation fails and the service has resumed.

The contributor in PR #50 reports a complete Evolve 75 direct-USB update from
2.32.0 to 2.38.0 on runtime ID 2465. The earlier Link 370 update on 1.2.0 needed
manual completion. Unattended patched Link 370 updates, other Evolve 75 variants and
recovery after power loss remain unqualified. The separate Evolve2 40 Sitel
preparation timeout remains unresolved.

## 1.2.0 — 2026-10-03

Add Off, ANC and HearThrough controls for Evolve2 85 using its `ancMode`
catalog property and confirmed command values. The contributor tested all three
modes through Link 380. Direct USB remains untested; the mixed HearThrough mode
and HearThrough level are not offered.

Debug saves a new numbered report when an older file exists and prints the
exact filename. Reports now retain firmware interface failure reasons and
include USB hub, controller and relevant kernel audio details.

Improve Sitel firmware reboot handling, recovery metadata and update-interface
selection. Evolve2 40 now opens the reported interface, but its latest hardware
test still times out during preparation before firmware transfer. A complete
firmware update remains unconfirmed.

Add experimental `jabridge sound recover` for Evolve2 30 SE over direct USB.
It briefly opens the headset microphone, discards capture and restarts playback.
It refuses calls, other recordings and changed device targets. PipeWire commands
include the required arguments, detect reported errors and wait between steps.
Audible recovery has not been confirmed; the separate kernel mixer problem is
not fixed by this command.

## 1.1.0 — 2026-09-17

Fix missing controls and incomplete terminal screens caused by the keyboard
reader changing shared terminal output flags. Search polling and device
selection now run outside the UI loop, keeping navigation and resizing
responsive while the service is busy.

Redraws are capped at 30 FPS. Rapid input is processed without drawing a
separate frame for every key, and idle screens do not redraw repeatedly.
Search messages are centered, and startup progress animates at 30 FPS.

Terminal checks cover output backpressure, slow service replies, rapid input,
resizing and visible key hints.

Firmware support adds USB DFU model profiles, Sitel wired devices and DECT
bases, wireless Engage updates, UC Voice headsets and PanaCast camera paths.
Engage 75 and 75 SE include all nine components and a standalone Bluetooth
flash program. Recovery checks preserve the selected archive and device
identity, and interrupted radio settings are completed on retry.

Engage 75 and 75 SE validation uses the simulator. No physical device was
available for those models. Pro 9460/9465/9470 and Pro 925/935 are outside
this release's added support.

Add an experimental `jabridge headset volume PERCENT` command for Evolve2 30 SE
(0b0e:0e36), firmware 1.11.0, connected directly by USB. It requests the headset's
own volume and records the request in debug history. The reporter in issue #44
confirmed that volume writes work on his headset and tested saved-level reads.
Saved readings can stay stale and differ from current playback. Other USB
variants have software test coverage and still need physical testing.
At its volume limits, the headset may also send a normal volume key to Linux.

Headset volume support now uses model, firmware and connection profiles. The
four Evolve2 30 SE USB layouts have separate checks. `headset volume get` reads
the saved level, and `headset volume info` shows supported operations without
sending a volume query. Debug reports include the playback profile, route state
and PipeWire volume to help investigate silent audio after reconnecting.

## 1.0.2 — 2026-09-15

Interactive startup now checks for a new Jabridge app version and asks whether
to update. Yes installs the signed release and restarts the same menu or
command. No, Enter or end of input continues without updating.

The TUI update screen accepts Y or N immediately and supports arrow-key
selection with No selected by default. The update screen and main menu have
a shared dark theme, mint highlights, softer borders and aligned menu items.
Fixed RGB colors also keep firmware, settings and status text readable across
terminal themes. Downloading and device startup stay inside the styled UI.

The update check has a two-second timeout. Failed checks do not block normal
use. Help, version output, JSON output, redirected streams, setup, service
commands and the background daemon do not show the prompt. The explicit
`jabridge update` and `jabridge update --check` commands keep their behavior.

## 1.0.1 — 2026-09-15

Fix Evolve2 40 firmware updates being rejected with a message asking for an
Engage 50 II. The shared Sitel updater now uses each model's runtime IDs,
bootloader ID and complete image set. Evolve2 40, Evolve2 40 SE, Evolve2 30,
Evolve2 30 SE and Connect 4h use their headset and sound-prompt images;
Engage 50 II keeps its separate controller image and activation step.

The menu, command line, debug report and recovery path use the same model
profiles. Other Sitel models report their own unsupported model instead of
asking for an Engage or falling through to the CSR updater.

Regression checks cover every added runtime variant, wrong-model rejection,
interrupted recovery and transfers of original firmware files through an
isolated test peer. These checks do not establish physical update or recovery
results for the newly added models. Other firmware families retain their
existing support limits.

Release builds and archive names now follow the application version, and the
signed application-update test accepts the actual release version. A new
codebase guide explains the main components and firmware flow.

## 1.0.0 — 2026-09-10

The native Go rewrite, renamed from jLink to Jabridge.

The CLI and terminal menu use a shared background service with local JSON-RPC
IPC. This release adds clearer device selection, scrolling settings, typed
choices, battery validation, supported controller settings and Bash completion.

PipeWire controls cover volume, mute and default audio devices. Supported
microphone activity can drive busylights. Optional media-button handling is
available, with safeguards against duplicate actions and interrupting calls.

Debug reports include access checks, device capabilities and private operation
history. Improved IPC handling covers cancellation, duplicate replies, disconnects
and replacement devices that reuse an ID.

App updates use signed release archives and refresh Bash completion even when
the service is stopped. Updates also refresh the installed binary when run from
a download folder. Device firmware uses separate
model/format checks and confirmation. The USB DFU release-checksum comparison
is corrected; CSR image CRCs and legacy chunk limits are checked before transfer.

Firmware installation uses sealed file snapshots and attachment-bound device
handles. CSR replies check their source, length and command echo, and early
events are kept in a bounded queue. Footer timeouts no longer imply success;
the selected USB port and installed version must be verified after reboot.

Firmware updates include native paths for supported Link, Speak and Evolve
models, plus new direct-USB previews for Evolve3 and Engage 50 II with Link Call
Control. Engage recovery can resume the controller step without repeating a
completed headset update. Controller downgrades are not supported.

A real Link 380 firmware reinstall passed. The newer Engage and Evolve3 update
paths passed software checks and still need physical update and recovery tests.
Support depends on the model and feature; this release does not claim every
Jabra device or firmware operation has been tested.
