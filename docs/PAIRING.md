# Pair a headset with a Link dongle

A Link dongle is pre-paired with the headset it ships with. If the dongle has
never been paired with your headset, it will not connect to it, and pairing the
headset with your computer's own Bluetooth does not change that.

On Windows and macOS, Jabra Direct does this pairing. On Linux, Jabridge does
the same thing through **Find headset**.

## Dongles that can make a fresh pairing

Find headset is available for:

| Dongle | USB ID |
| --- | --- |
| Link 370 | `0b0e:245e` |
| Link 380 | `0b0e:24c7`, `0b0e:24c8`, `0b0e:24c9` |
| Link 390 | `0b0e:2e56`, `0b0e:2e57` |

Other USB IDs do not offer it. To see what you have and whether pairing is
enabled for it:

```sh
jabridge status
jabridge ipc devices
```

`jabridge ipc devices` includes `"searchConnect": true` when the connected
dongle allows pairing.

## Pair a headset

1. Plug the dongle in and start the service:

   ```sh
   jabridge service start
   ```

2. Put the headset into Bluetooth pairing mode. On most headsets, hold the
   call/answer button for about 5 seconds until its light flashes. Some models
   have a separate On/Off/Pairing switch instead — see the headset's manual.

   Pairing mode also drops any existing Bluetooth link between the headset and
   the computer.

3. Open the menu and choose **Find headset**:

   ```sh
   jabridge
   ```

4. Wait for the headset to appear. If both a Classic and an LE entry show up,
   pick one, and note which one you chose if you later report a problem.

5. Select the headset and connect.

Q stops a search that is still running. A pairing reply alone does not prove a
working audio connection: test a call, where the dongle should carry both the
speaker and the microphone.

## If the headset does not appear

- Make sure the headset is in pairing mode with its light flashing, not just
  switched on.
- Close other device-control apps that may be holding the dongle.
- Restart the service and try again:

  ```sh
  jabridge service restart
  ```

- Keep the dongle plugged in during the search.

Still stuck? Save a report and [open an issue](https://github.com/Watchdog0x/jabridge/issues/new)
with your headset model:

```sh
jabridge debug --output jabridge-pairing.txt
```

## Pairing from a script

The service exposes the same search over its socket: `bt.search` starts a
20-second scan, `bt.search.status` returns the state, results and a session
token, and `bt.search.connect` connects the chosen result using that token.
See [IPC.md](IPC.md) for the message format and the pairing permission.
