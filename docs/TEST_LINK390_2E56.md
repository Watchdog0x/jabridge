# Link 390 pairing and dongle controls

For all Link 390 USB IDs (`0b0e:2e50`, `0b0e:2e51`, `0b0e:2e56`, and
`0b0e:2e57`; tracked in issues [#59](https://github.com/Watchdog0x/jabridge/issues/59)
and [#111](https://github.com/Watchdog0x/jabridge/issues/111)), Jabridge
enables pairing list reads, dual mode search (Bluetooth Classic and Bluetooth
LE), fresh pairing, remembered device connect, disconnect, and forget,
supported dongle settings with live readback, and bound Link 390 reset by
default without any environment option.

An Evolve2 85 user [reported successful pairing](https://github.com/Watchdog0x/jabridge/issues/59#issuecomment-7476505828)
on Arch Linux with Link 390 `0b0e:2e56` (variant `04-10`, firmware `3.0.0`,
with Evolve2 85 `0b0e:24b9`, firmware `1.5.7`), and a Link 390 `0b0e:2e50`
(variant `04-0F`) updated cleanly from `1.4.6` to `3.3.16` in issue
[#111](https://github.com/Watchdog0x/jabridge/issues/111). All safety checks
stay active: live USB port, attachment generation, and serial binding,
exclusive port control gates, exact catalog matching, setting readback
verification, and single attempt reset guards.

## Pair or manage a headset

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
and connect. Remembered devices can also be connected, disconnected, or
forgotten from **Remembered devices**, and bound reset is available in
**Dongle settings**.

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
Bluetooth Classic or Bluetooth LE. If you also check remembered device actions,
audio, microphone, dongle settings, reset, or reconnecting after turning the
headset off and on (or placing buds in and out of the charging case), report
those results separately. A pairing reply alone does not prove a working audio
connection or reconnect behavior.

No new log is needed if it works. If something fails, copy the on screen error
and save the latest report from the same service:

```sh
jabridge debug --output jabridge-link390-2e56.txt
```

The report includes a **Recorded device action evidence** summary showing
recent `pairing-search`, `pairing-pair`, `pairing-connect`,
`pairing-disconnect`, `pairing-forget`, `reset`, and firmware or voice language
install outcomes (`PASS` or `FAIL`) with zero MAC addresses, device names, or
serial numbers.
