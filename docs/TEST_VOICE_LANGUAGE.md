# Voice language updates

This update path has software tests and works by default for supported Protocol
17 headsets (Evolve3 65 and Evolve3 45 USB variants) without an environment
variable. Keep the original official firmware ZIP and recovery record if it
stops. The headset may need recovery if an update fails. File checks use the
official catalog checksum and a saved SHA256 of the archive.

Keep the headset connected directly by USB and match the official firmware
archive to the installed main firmware version.

List languages without changing a device:

```bash
./jabridge firmware languages firmware/Jabra_Evolve3_65_v1.0.1_2549_vector_Duo.zip
```

Change to German:

```bash
./jabridge firmware install \
  firmware/Jabra_Evolve3_65_v1.0.1_2549_vector_Duo.zip --language German
```

The command checks the device and asks you to type `INSTALL`. It restarts the
headset and reads back the language and voice pack version. Please check that
the spoken prompts are German, Jabra Plus shows German, and sound, microphone,
and reconnecting still work. Then repeat with `--language English` and check
again.

The menu also offers **Firmware → L Voice language** by default.

If a commit is unconfirmed, reconnect USB and repeat the exact language command
with the same ZIP. It asks for `RECOVER` and only reads the headset. Do not
delete the recovery record or start a different firmware update. If the headset
is confirmed unchanged after reconnecting, `RECOVER` clears the record and says
the update did not apply. You can then deliberately start a new update. A state
matching neither the old nor requested language stays blocked.
