# Using Jabridge

Dongle settings can offer Auto pairing, Wireless range, Softphone integration,
Headset ringer, Preferred connection mode, Computer audio, Bluetooth radio, and
other supported catalog controls across Link 370, Link 380, Link 390, and Link
400 dongles. Link 390 `2e56` or `2e57`, variant `04-10`, firmware `3.2.0` uses
the verified Link 390 configuration flow. Editing dongle settings is separate
from Prioritize computer audio and does not enable extra pairing or reset
actions.

For downloads and setup, see the [quick start](../README.md#start).

## Navigation

| Key | Action |
| --- | --- |
| `w`, `k`, or `↑` | Move up |
| `s`, `j`, or `↓` | Move down |
| `PgUp` or `PgDn` | Jump a page in long lists |
| `Home` or `End` | Jump to the first or last item |
| `/` | Filter rows on Dongle or device settings screens (`Esc` clears) |
| `Enter` | Select or edit an option |
| `q` | Go back |

### Side Menu

| Key | Action |
| --- | --- |
| `1`, `2`, `3`, `4` | Select the option shown on screen |
| `Enter` | Open or confirm the selected option |
| `q` | Go back |

Long lists scroll as you move. Numeric settings open a bounded integer editor
where `↑`/`↓` step by `1` and `Shift+↑`/`Shift+↓` or `PgUp`/`PgDn` step by `5`,
with inline range validation before saving. The Home menu also provides
**Busylight** (choose `Auto`, `On`, or `Off` and view live call state),
**Buttons** (view HID button sources and toggle `play-pause` music control),
**Diagnostics** (view only device checks and exact versus fallback catalog
profile status), and **Check for app update** when self updates are enabled.
Choose Quit from the main menu to close the app.

**Find headset** is available on Link 370 USB ID `245e`, Link 380 USB IDs `24c7`, `24c8` and `24c9`, and Link 390 USB IDs `2e50`, `2e51`, `2e56`, and `2e57`. Link 370 `245e` also allows remembered device connect and disconnect while keeping forget and factory reset off. Link 380c `24c9` ([pairing guide](TEST_LINK380C.md)) and Link 390 `2e50`, `2e51`, and `2e56` ([Link 390 pairing guide](TEST_LINK390_2E56.md)) enable fresh pairing by default without a test option while keeping remembered device changes and factory reset off. Other USB IDs do not show it. Where it is shown, choose it and put your headset in pairing mode. Q stops the search. You can also run the same pairing search from the shell with `jabridge ipc bt` (`search`, `status`, `stop`, and `connect`); see [IPC.md](IPC.md). `jabridge debug` reports whether pairing is enabled for your dongle. See [Pair a headset with a Link dongle](PAIRING.md).

## App updates

When you open Jabridge in a terminal, it checks for a new app version. If one
is available, the menu shows an update screen. Press `Y` to update or `N` to
continue. You can also use the arrow keys and Enter; No is selected by default.


The command line asks:

```text
A new Jabridge update is available: VERSION
Update now? (yes/no) [no]:
```

Type `yes` to update and restart, or `no` to continue. Enter also means no.
The prompt appears before the menu or command starts. If the check fails or
takes more than two seconds, Jabridge continues normally. Scripts and
background services do not get the prompt.

You can also update directly:

```bash
./jabridge update
```

This updates the app, not your device firmware.

## Noise control on Evolve2 85

Switch between ANC, HearThrough and Off:

```bash
jabridge settings set headset.noise-control anc
jabridge settings set headset.noise-control hearthrough
jabridge settings set headset.noise-control off
```

These modes were tested on Evolve2 85 through Link 380 in
[PR #48](https://github.com/Watchdog0x/jabridge/pull/48). Direct USB is untested.
The mixed HearThrough mode and HearThrough level are not offered.

## Headset volume (experimental)

For supported Evolve2 30 SE models with firmware 1.11.0, connected directly by USB:

```sh
jabridge headset volume 50
```

Start audio playback, then use this command to change the headset’s own volume.
The headset rounds requests to its internal steps. At a volume limit, it may
also send a normal volume key to Linux.
`jabridge sound volume` controls Linux volume separately.

Check support for your selected model and connection:

```sh
jabridge headset volume info
```

Read the saved headset level:

```sh
jabridge headset volume get
```

The saved level can differ from the current playback volume. Running
`jabridge headset volume` without a value also reads the saved level.

Volume writes and saved-level reads have been tested on the Evolve2 30 SE
(0b0e:0e36) from [issue #44](https://github.com/Watchdog0x/jabridge/issues/44).
The four USB variants (0e36, 0e37, 0e38 and 0e39) have model-specific checks tested
against their original firmware. The other three variants still need physical
testing. Saved readings can stay unchanged for several seconds after a volume
request and do not verify current playback. A headset-volume command through a Link
dongle is still being investigated; it is not enabled yet.

## Commands

See all commands:

```bash
./jabridge --help
```

| Command | What it does |
| --- | --- |
| `./jabridge status` | Show connected devices |
| `./jabridge battery` | Show battery level |
| `./jabridge busylight` | Show or change busylight mode |
| `./jabridge clock` | Read or sync a base station clock |
| `./jabridge settings` | View or change settings |
| `./jabridge sound` | Control volume and microphone |
| `./jabridge firmware` | Check device firmware |
| `./jabridge update` | Update Jabridge |
| `./jabridge service status` | Check the background service |

### Busylight and automatic call detection

The background service starts in `auto` mode and watches PipeWire audio streams
to toggle the headset busylight automatically during voice and video calls.
It recognizes communication streams and common browsers, WebRTC voice engines,
and desktop meeting apps when they capture from a Jabra microphone, or when
they use a separate desk microphone while sending call audio to a Jabra
headset output. Music and video playback alone never turn the light on.

```sh
jabridge busylight
jabridge busylight auto
jabridge busylight on
jabridge busylight off
```

Add `--json` for structured output, or open **Busylight** from the terminal
menu to switch between **Auto**, **On**, and **Off**. When the service stops,
it turns off any busylight it left on.

### Base station clock

On Engage 75 and Engage 75 SE bases connected over USB, read the base station
clock or sync it to your computer's local time:

```sh
jabridge clock
jabridge clock sync
```

Add `--json` for structured output. You can also sync the base clock directly
from the **Base clock** row in the **Headset settings** screen of the terminal
menu. Jabridge probes address `3` then address `1` with a view only read before
sending any write, writes your local time only to the verified address, and
reads the clock back right away to confirm it matches within 5 seconds.
Automatic clock sync on connect stays off by default.

### Dynamic catalog settings and cameras

Settings listed in Jabra's model catalog without a custom row in Jabridge are
read through Jabra's published property definitions across headset, base,
controller, and camera addresses (`1` to `4`). When a setting passes safety
checks and answers a live read, you can change it in the menu or with
`jabridge settings set` on both exact and fallback firmware profiles, including
configuration mode controls that restart the device. Every edit reads the
device first, checks the acknowledgement, and reads the setting back to confirm
the new value. Direct USB Jabra cameras with an empty public catalog (such as
the PanaCast 20) run a live discovery probe in settings so supported controls
can be changed with readback verification, while `jabridge debug` stays view
only and sends no writes.

## Problems

### Silent playback on Evolve2 30 SE

If audio is playing but you hear nothing, this experimental command tries the
recovery sequence reported in [issue #44](https://github.com/Watchdog0x/jabridge/issues/44).
It currently supports Evolve2 30 SE connected directly by USB.

Stop calls and recordings first, keep audio playback running, then choose
**Recover audio** on the **Sound** screen for your USB output or run:

```sh
jabridge sound recover
```

This briefly opens the headset microphone and discards the captured audio while
restarting playback. It leaves volume, mute and the selected audio profile alone.
Check whether you can hear sound afterward. Audible recovery has not been
confirmed. This command does not fix the separate Linux kernel mixer problem.

### Debug report

Before opening an issue, save a debug report:

```bash
./jabridge debug --output jabridge-debug.txt
```

If that file already exists, Jabridge saves a new report as `jabridge-debug-1.txt`, then `jabridge-debug-2.txt`, and so on. The command shows the exact file to attach.

Check that file before sharing it. Then [open an issue](https://github.com/Watchdog0x/jabridge/issues/new), attach the file and tell us your device model and what went wrong. Debug does not change settings or firmware.

### Link 390 settings

Wireless range, softphone integration, headset ringer, preferred connection mode,
computer audio, and Bluetooth radio are supported on Link 390 `2e56`/`2e57` and
other Link dongles that answer those controls. Link 390 `2e56`/`2e57`, variant
`04-10`, firmware `3.2.0` uses the verified Link 390 configuration flow; other
Link dongles and firmware versions use live read before write and readback
checks.

```bash
jabridge settings set dongle.wireless-range low
jabridge settings set dongle.softphone-integration on
jabridge settings set dongle.headset-ringer on
```

Range choices are `normal`, `low` and `very-low`. Range, softphone, and
Bluetooth radio changes may restart the dongle. Jabridge waits for verified
reads before showing success. If the result is unknown, read the setting again
before retrying.

### Reset Link 390

Reset is available in Dongle settings for USB ID `2e57`, variant `04-10`,
firmware `1.3.0`. Press `2`, read the warning, then press `2` again. `Q` cancels.
Stop calls and audio first. Settings may return to defaults and your headset
may need pairing again. An address-only record can remain.

Jabridge reports whether the dongle restarted and returned. This does not
prove that every setting or pairing was removed. If the result is unknown,
reconnect the dongle or restart the service before trying reset again. If it
stays missing, reconnect USB. This recovery flow has software tests; the current
build still needs a physical test. Other Link 390 firmware keeps reset off.
