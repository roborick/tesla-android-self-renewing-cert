# Tesla Android: certificate fix for testing

An unofficial fork of [tesla-android/android-vendor-tesla-android](https://github.com/tesla-android/android-vendor-tesla-android),
not affiliated with the Tesla Android project or Tesla. It gives a Raspberry Pi running
**Tesla Android 2026.22.1** a certificate that renews itself, so the car's browser does
not stop working when the one built into a release expires.

> **Tested on one real device so far, and not yet in a car.** It installs and gets its
> certificate on a ready-made Compute Module 4 box running 2026.22.1. A regular Pi 4 and
> automatic renewal on a device are untested. Back up your SD card first, and never test
> while driving.

## What it changes

| Fix | Detail |
| --- | --- |
| Certificate | Obtained and renewed on the Pi through Let's Encrypt, for a free address that needs no account |
| Frozen video | The page recovers after a video decoder error |
| Security | Other web sites open in the car can no longer change settings, send touches or watch the screen. The touch, video, sound and GPS services can only be reached through the web server |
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
   **USB debugging** and **ADB over network** in **Developer options**. If there is no **ADB
   over network**, turn on **Wireless debugging**, tap **Pair device with pairing code**, and
   run `adb pair` with the address and code shown. Then use the address and port on the
   Wireless debugging screen below.
2. Download this repository, open a terminal in it, and run:

```sh
adb connect <Pi address>
tools/certd-install.sh check     # changes no files; stops if this is not stock 2026.22.1
tools/certd-install.sh install   # prints your Pi's own address
adb reboot
```

   The first time, `install` may ask for a restart before it changes anything. Restart, connect
   `adb` again and run `install` once more.
3. Leave the Pi online for 5 minutes, then run `tools/certd-install.sh status`. It should
   say `issued by` Let's Encrypt.
4. Turn **ADB over network** or **Wireless debugging** off again. While it is on, others on the same network may be
   able to control the Pi.
5. Open it in the car as described below.

## Open it in the car

You do not need to know or remember your Pi's address.

1. Connect the car to the Pi's own Wi-Fi.
2. In the car's browser, type **`http://device.teslaandroid.com`**. Type the `http://` part
   too: with `https://` you still get the expired certificate warning.
3. The Pi sends you to its own address, such as `https://k7m2pq.dashperch.com`.
4. Bookmark that page and use the bookmark from then on.

Every Pi has a different address. `install` prints yours when it sets it up.

If step 2 does not take you there:

- The Pi may not have its certificate yet. It needs internet to get the first one; check with
  `tools/certd-install.sh status`.
- The car may not be on the Pi's Wi-Fi. The address does not work from other networks, such as
  your home Wi-Fi.

The free address comes from a small service run by this fork's maintainer
([source](services/names/worker.js)). It stores the random name, a hash of the Pi's access
token, dates, and a one-way code made from your internet address to limit abuse. It never
receives your certificate's private key, your screen or your traffic. As with any address on
someone else's domain, you are trusting its owner, who controls where the name points. Use
your own domain if you prefer not to. Certificate names are listed in public logs. If the
service ever stops, your certificate will no longer renew.

To use a DuckDNS name or your own domain instead, see [services/certd](services/certd/README.md).
To update, download this repository again and run `install` again; your address is kept.
To go back: `tools/certd-install.sh uninstall`, then reboot.

## Report a result

Please [open an issue](../../issues/new/choose) whether it worked or not. Never post
access tokens. Report security problems [privately](SECURITY.md).

## Licence

The Tesla Android project [publishes its software](https://github.com/tesla-android/android-raspberry-pi)
under the [GPL-3.0](LICENSE), and the changes here are under the same licence. Third-party
files that came with the original project, such as `AutoKit.apk`, keep their own terms.
Source for every program added here is in this repository, and automated checks confirm that
the ready-made `tesla-android-certd` matches it.
