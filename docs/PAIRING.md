# Pair a headset with a Link dongle

A Link dongle comes pre paired with the headset it ships with. If the dongle
has never been paired with your headset, it will not connect to it, and pairing
the headset with your computer's own Bluetooth does not change that.

On Windows and macOS, Jabra Direct does this pairing. On Linux, Jabridge does
the same thing through **Find headset** or `jabridge ipc bt`.

## Dongles that can make a fresh pairing

Find headset is available for:

| Dongle | USB ID |
| --- | --- |
| Link 370 | `0b0e:245d`, `0b0e:245e`, `0b0e:24ae` |
| Link 380 | `0b0e:24c7`, `0b0e:24c8`, `0b0e:24c9`, `0b0e:24ca`, `0b0e:24e9` |
| Link 390 | `0b0e:2e50`, `0b0e:2e51`, `0b0e:2e56`, `0b0e:2e57` |

Other USB IDs do not offer it. To see what you have and whether pairing is
enabled for it, start the service first so `jabridge ipc devices` can reach it:

```sh
jabridge service start
jabridge status
jabridge ipc devices
```

`jabridge ipc devices` includes `"searchConnect": true` when the connected
dongle allows pairing.

## Pair a headset

1. Plug the dongle in and make sure the service is running:

   ```sh
   jabridge service start
   ```

2. Put the headset into Bluetooth pairing mode. On many Jabra Evolve and
   Evolve2 headsets, hold the dedicated Bluetooth button or slide and hold the
   three position power and pairing switch until the light flashes blue. On
   other models, hold the call/answer button for about 5 seconds until the light
   flashes. See your headset's manual if unsure.

   On multipoint models, entering pairing mode does not forget an existing
   Bluetooth pairing with your computer's own Bluetooth adapter (BlueZ). If the
   headset was paired directly to your computer before, disconnect or remove
   that old Bluetooth pairing in your desktop settings so audio does not route
   to the wrong link.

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

* Make sure the headset is in pairing mode with its light flashing, not just
  switched on.
* Close other device control apps that may be holding the dongle.
* Restart the service and try again:

  ```sh
  jabridge service restart
  ```

* Keep the dongle plugged in during the search.

Still stuck? Save a debug report:

```sh
jabridge debug --output jabridge-pairing.txt
```

Check the file before sharing it. Then [open an issue](https://github.com/Watchdog0x/jabridge/issues/new)
and attach the report with your headset model.

## Pairing from the shell or a script

You can run the same pairing search from the command line while the service is
running and your headset is in Bluetooth pairing mode:

```sh
jabridge ipc bt search
jabridge ipc bt status
jabridge ipc bt connect INDEX SESSION
```

Run `jabridge ipc bt stop` to cancel a running scan.

Over the local socket directly, `bt.search` starts a 20 second scan,
`bt.search.status` returns the state, discovered results, and session token,
`bt.search.stop` cancels a running scan, and `bt.search.connect` pairs the
chosen result using that token. See [IPC.md](IPC.md) for the message format and
the pairing permission.
