# Test Link 390 2e56 pairing

For Link 390 USB-C UC, USB ID `0b0e:2e56` (issue [#59](https://github.com/Watchdog0x/jabridge/issues/59)).
This optional preview is off by default and has not paired on that variant yet.
It enables pairing list reads, dual-mode (Bluetooth Classic and Bluetooth LE)
search, and fresh pairing only.

Pairing can change saved pairings. This preview cannot connect, disconnect, or
forget remembered headsets, change dongle settings, or factory reset this
dongle. Other Link 390 USB IDs (`0b0e:2e50`, `0b0e:2e51`) stay off.

## Start the isolated test service

Close other device-control apps and stop your normal Jabridge user service
first.

- Official installation:

```sh
jabridge service stop
```

- Package-managed installation (for example NixOS):

```sh
systemctl --user stop jabridge
```

If you are using a standalone or downloaded test binary, keep it in a separate
folder and do not run `setup` from it. On NixOS or other package-managed
installs, use either that binary (`./jabridge`) or your packaged `jabridge`
command below.

In one terminal, start an isolated service on a custom socket with the preview
option:

```sh
JABRIDGE_ENABLE_LINK390_2E56_SEARCH_CONNECT=I_ACCEPT_UNTESTED_PAIRING \
JABRIDGE_SOCKET="$XDG_RUNTIME_DIR/jabridge-link390-2e56.sock" \
  ./jabridge --daemon
```

In a second terminal, open the menu against the same socket (do not set the
preview variable on the menu):

```sh
JABRIDGE_SOCKET="$XDG_RUNTIME_DIR/jabridge-link390-2e56.sock" \
  ./jabridge
```

The option belongs on the service only. Without it, list, search, and pairing
stay off. The global experimental-writes option does not enable this path.

## Pair and check reconnect

Put your headset (for example Evolve2 Buds) into Bluetooth pairing mode, then
choose **Find headset**. Select the headset and connect.

Note whether the headset appears as **Bluetooth Classic**, **Bluetooth LE**, or
both, and which entry you selected.

Please report:

- whether the headset appears and connects,
- which Bluetooth type was shown and selected,
- whether audio and microphone work, and
- whether the headset reconnects after turning it off and on (or placing buds in
  and out of the charging case).

An acknowledgement by itself is not a confirmed connection. No new debug report
is needed if everything works. If something fails, copy the on-screen error and
save one report from the same test service:

```sh
JABRIDGE_SOCKET="$XDG_RUNTIME_DIR/jabridge-link390-2e56.sock" \
  ./jabridge debug --output jabridge-link390-2e56.txt
```

## Finish

Close the test menu, press `Ctrl+C` in the test service terminal, and start your
normal service again (`jabridge service start` or
`systemctl --user start jabridge`).

This preview does not qualify remembered-device edits, headset settings,
firmware updates, or factory reset.
