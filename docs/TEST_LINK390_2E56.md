# Link 390 2e56 pairing

For Link 390 USB ID `0b0e:2e56` (issue [#59](https://github.com/Watchdog0x/jabridge/issues/59)),
Jabridge enables pairing list reads, dual mode search (Bluetooth Classic and
Bluetooth LE), and fresh pairing by default without a test option. An Evolve2 85
user [reported successful pairing](https://github.com/Watchdog0x/jabridge/issues/59#issuecomment-7476505828)
on Arch Linux with the earlier 1.8.0 preview build (Link 390 `0b0e:2e56`,
variant `04-10`, firmware `3.0.0`, with Evolve2 85 `0b0e:24b9`, firmware
`1.5.7`). That report covers one setup and did not record whether the headset
appeared as Bluetooth Classic or Bluetooth LE.

Link 390 USB IDs `0b0e:2e50` and `0b0e:2e51` now also enable pairing list reads,
dual mode search, and fresh pairing by default, matching `0b0e:2e56` (tracked
in issue [#111](https://github.com/Watchdog0x/jabridge/issues/111)). Remembered
device connect, disconnect, and forget, and factory reset remain disabled for
`0b0e:2e50`, `0b0e:2e51`, and `0b0e:2e56`. Supported dongle settings can be
edited with live readback checks. The old service start preview option is no
longer used.

## Pair a headset

Update through your package manager, or for official downloads run:

```sh
jabridge update
```

Close other device control apps and open the menu:

```sh
jabridge
```

Put your headset into Bluetooth pairing mode, then choose **Find headset**.
Jabridge searches both Bluetooth Classic and Bluetooth LE. Select the headset
and connect.

The menu uses the running service's pairing permission. If an older service
(such as 1.8.0 or earlier) still has pairing disabled, update and restart that
service too. For an official installation:

```sh
jabridge service restart
```

For package managed installations (such as NixOS), restart your user service
using your package's service instructions (for example
`systemctl --user restart jabridge`).

## Report a problem

Say whether the headset appears and connects, and note whether it was listed as
Bluetooth Classic or Bluetooth LE. If you also check audio, microphone, or
reconnecting after turning the headset off and on (or placing buds in and out of
the charging case), report those results separately. A pairing reply alone does
not prove a working audio connection or reconnect behavior.

No new log is needed if it works. If something fails, copy the on screen error
and save the latest report from the same service:

```sh
jabridge debug --output jabridge-link390-2e56.txt
```

This procedure does not test remembered device edits, headset settings, firmware
updates, or factory reset.
