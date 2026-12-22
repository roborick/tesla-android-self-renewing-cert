# Tesla Android: certificate fix for testing

An unofficial fork of [tesla-android/android-vendor-tesla-android](https://github.com/tesla-android/android-vendor-tesla-android),
not affiliated with the Tesla Android project or Tesla. It gives a Raspberry Pi running
**Tesla Android 2026.22.1** a certificate that renews itself, so the car's browser does
not stop working when the one built into a release expires.

> **Not yet tested on a real Pi or in a car.** It passes automated tests and an Android 14
> emulator. Back up your SD card first, and never test while driving.

## What it changes

| Fix | Detail |
| --- | --- |
| Certificate | Obtained and renewed on the Pi through Let's Encrypt, for a free DuckDNS name or your own domain |
| Frozen video | The page recovers after a video decoder error |
| Security | Other web sites open in the car can no longer change settings, send touches or watch the screen |
| Settings service | No crash when hardware details cannot be read; no display restart when nothing changed |
| Touch service | No crash when the touch device cannot be opened |

The settings and touch fixes build on work by
[akmarinov](https://github.com/akmarinov) ([details](services/companions/README.md)).

**Not included:** fixes for screen capture and for constant GPS writes to the SD card. They
need a full Android build. akmarinov's `perf/quick-wins` branches have both.

## Install

You need a computer with `adb` and `bash` (on Windows, use WSL or Git Bash), on the same
network as the Pi.

1. On the Pi, open **Settings > About**, tap **Build number** seven times, then turn on
   **USB debugging** and, if shown, **ADB over network** in **Developer options**.
2. Sign in at [duckdns.org](https://www.duckdns.org) and add a name, such as `myname`. Use
   an account that holds no other names, because the Pi stores its token.
3. Download this repository, open a terminal in it, and run:

```sh
adb connect <Pi address>
tools/certd-install.sh check     # changes no files; stops if this is not stock 2026.22.1
tools/certd-install.sh install myname.duckdns.org
adb reboot
```

4. Leave the Pi online for 5 minutes, then run `tools/certd-install.sh status`. It should
   say `issued by` Let's Encrypt.
5. In the car, join the Pi's Wi-Fi and open `https://myname.duckdns.org`.

To use your own domain, see [services/certd](services/certd/README.md).
To go back: `tools/certd-install.sh uninstall`, then reboot.

## Report a result

Please [open an issue](../../issues/new/choose) whether it worked or not. Never post your
DuckDNS token.

## Licence

The Tesla Android project [publishes its software](https://github.com/tesla-android/android-raspberry-pi)
under the GPL-3.0, and the changes here are under the same licence. Bundled third-party code
keeps its own notices. Source for every program added here is in this repository.
