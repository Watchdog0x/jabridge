# Jabridge: Jabra Direct for Linux

Control Jabra headsets and dongles on Linux. Change settings, manage sound and update supported firmware.

Made by the community. This is not an official Jabra product.

![Jabridge main menu](docs/tui-example.png)

*Example menu with sample data.*

## Start

[Download Jabridge](https://github.com/Watchdog0x/jabridge/releases/latest), extract it and open the folder in a terminal:

```sh
./jabridge setup
./jabridge
```

Follow the setup prompts. Use the arrows to move, Enter to choose and Q to go back.

## Update

Press Y when Jabridge offers an update, or run:

```sh
./jabridge update
```

![Jabridge update screen](docs/update-example.png)

*Older example update screen. No is selected by default.*

## Headset firmware

Open **Firmware**, choose your device and follow the steps. Keep it plugged in until the update finishes.

Support depends on your model. Evolve2 40 still has an [unresolved firmware problem](docs/FIRMWARE.md#known-limitation-evolve2-40-firmware).

## Experimental controls

Equalizer, noise button cycle and power saving can be changed when your device
answers those controls and matches Jabra model data. These controls have not
been fully tested on hardware. See the [control test steps](docs/TEST_EVOLVE3_CONTROLS.md).

Link 370 `245e` supports Find headset, fresh pairing, and remembered device
connect and disconnect after hardware testing with Evolve2 65 Flex and Evolve
75 (forgetting remembered devices and factory reset remain off). Link 380c
`24c9` ([pairing guide](docs/TEST_LINK380C.md)) and Link 390 `2e56`
([Link 390 2e56 pairing guide](docs/TEST_LINK390_2E56.md)) support Find headset
and fresh pairing without a test option after users reported successful pairing
with Evolve2 85. Remembered device changes and factory reset remain limited on
those dongles, while supported dongle settings can be edited with read before
write and readback checks.

Supported catalog settings and discovered camera controls can be edited through
`jabridge settings` or the menu with read before write and readback checks,
including configuration mode settings that restart the device.
Engage 75 and Engage 75 SE bases also support reading and syncing the base
clock with `jabridge clock` and `jabridge clock sync`. Automatic busylight
control follows active voice and video calls through PipeWire out of the box
and can be changed with `jabridge busylight` or the **Busylight** menu screen.

## Need help?

Save a debug report:

```sh
./jabridge debug --output jabridge-debug.txt
```

Check the file before sharing it. [Open an issue](https://github.com/Watchdog0x/jabridge/issues/new) and attach the report with your headset model and what went wrong.

## Package-managed builds

Package maintainers can [let their package manager handle updates and setup](docs/DEVELOPMENT.md#package-managed-builds).

## Thank you

Thanks to [am4c130d](https://github.com/am4c130d), [delacor](https://github.com/delacor), [Danfro](https://github.com/Danfro), [keydon](https://github.com/keydon), [zetneteork](https://github.com/zetneteork), [Atem18](https://github.com/Atem18), [tiagoslucas](https://github.com/tiagoslucas), [DigitalCyberSoft](https://github.com/DigitalCyberSoft), [tareko](https://github.com/tareko) and everyone helping.

## More help

- [Commands and headset controls](docs/USAGE.md)
- [Pair a headset with a Link dongle](docs/PAIRING.md)
- [Tested devices and firmware recovery](docs/HARDWARE_TESTING.md)
- [Build from source and package options](docs/DEVELOPMENT.md)
- [Build your own interface](docs/IPC.md)

[License](LICENSE) · [Release notes](CHANGELOG.md)
