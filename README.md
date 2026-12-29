# Tesla Android: self-renewing certificate and production HTML UI

An unofficial fork of [tesla-android/android-vendor-tesla-android](https://github.com/tesla-android/android-vendor-tesla-android),
not affiliated with the Tesla Android project or Tesla. It gives a Raspberry Pi running
**Tesla Android 2026.22.1** a certificate that renews itself, so the car's browser does
not stop working when the one built into a release expires.

> **Tested on one real device, including parked in-car trials.** It installs and gets its
> certificate on a ready-made Compute Module 4 box running 2026.22.1. The owner accepted
> the low-delay player in parked testing and approved promotion to production. The new root
> URL has not yet been tested in the car; it reuses that same UI and player. A regular Pi 4
> and automatic renewal on a device remain untested. This is not a universal hardware or
> power-stability claim. Back up your SD card first, and never test while driving.

## What it changes

| Fix | Detail |
| --- | --- |
| Certificate | The Pi gets and renews its own certificate for `car.dashperch.com`, with no account needed |
| Frozen video | The page recovers after a video decoder error |
| Phone internet | The Pi can use your phone's hotspot while the car stays on the Pi's own Wi-Fi. Off until you set it up. **[Please leave it off for now](#use-your-phones-internet)** |
| Production HTML UI | Opens directly at `/`, without redirecting. Existing `/beta/` bookmarks still work; shared assets remain there internally |
| Low-delay sound | Owner-accepted parked playback (`ea4e2d6`): immediate playback and original catch-up boundary, without forced one-second buffering or playback-speed changes. Root-URL in-car verification is still pending |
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
2. Download this repository and open a terminal in it. In Git Bash or MSYS2 on Windows, run this
   first in each new terminal window, or Windows rewrites the Pi's file paths:
   `export MSYS2_ARG_CONV_EXCL='/data;/vendor;/system'`

   Then run:

```sh
adb connect <Pi address>:<port> # This port number is different than the one used to pair
tools/certd-install.sh check     # changes no files; stops if this is not stock 2026.22.1
tools/certd-install.sh install   # asks you to agree to the certificate terms
adb reboot
```

   The first time, `install` may ask for a restart before it changes anything. Restart, connect
   `adb` again and run `install` once more.
3. Leave the Pi online for 5 minutes, then run `tools/certd-install.sh status`. It should
   say `car.dashperch.com: issued by`, followed by an expiry date in the future.
4. Turn **ADB over network** or **Wireless debugging** off again. While it is on, others on the same network may be
   able to control the Pi.
5. Open it in the car as described below.

## Open it in the car

1. Connect the car to the Pi's own Wi-Fi.
2. In the car's browser, open **`https://car.dashperch.com`** and bookmark it.

The address is the same for everyone and opens the Pi whose Wi-Fi you are on. If it does not
open:

- The Pi may not have its certificate yet. It needs internet to get the first one; check with
  `tools/certd-install.sh status`.
- The car may not be on the Pi's Wi-Fi. The address does not work from other networks, such as
  your home Wi-Fi.

## Use your phone's internet

The Pi joins your phone's hotspot and keeps its own Wi-Fi running for the car, so you do not
need an LTE modem or a second Wi-Fi adapter. It reconnects by itself after a restart, and
the normal Wi-Fi keeps working when the phone is not there.

> **Dec 26: please do not turn this on for now.** One tester's Pi lost its own Wi-Fi after
> turning it on, because his phone's hotspot was on 2.4 GHz. That is fixed in this version, but
> he has not confirmed it yet. The certificate and the other fixes do not need this feature. If your Pi's Wi-Fi has disappeared, connect `adb` over a network cable, run
> `tools/certd-install.sh phone off`, wait a minute, then run `adb reboot`.

> **New and lightly tested:** on one Compute Module 4 box, not on a regular Pi 4 and not in a
> car. A test version connected to an iPhone; this version has only been tested with a home
> Wi-Fi network in the phone's place. Set it up while parked.

1. Install or update as described above, and restart the Pi.
2. Turn on the phone's hotspot. On an iPhone, open **Settings > Personal Hotspot**, turn on
   **Allow Others to Join**, and leave that screen open until the Pi has connected.
3. In the car's browser, open **`https://car.dashperch.com`** (or your own address).
   The production page includes this setting; `/beta/` is no longer required.
4. Tap the gear, then **Settings > Phone Wi-Fi**. Enter the hotspot's name and password and
   tap **Connect**. The car may drop off the Pi's Wi-Fi for up to a minute.
5. Unplug any network cable or LTE modem, because the Pi uses one internet connection at a time.
   The page should then say **The Pi is using the phone's internet.**

Or from a computer: `tools/certd-install.sh phone`, then `phone status`, or `phone off` to stop.
These can drop your `adb` connection; connect again if so.

If it does not connect:

- **Looking for the phone:** open the iPhone's Personal Hotspot screen again and keep the phone
  near the Pi.
- **2.4 GHz:** the phone's hotspot must use 5 GHz. On an iPhone, turn **Maximize Compatibility**
  off. On Android, choose 5 GHz or turn off **Extend compatibility** in the hotspot settings.
  Leave the Pi's own Wi-Fi on 5 GHz too: on our box it does not start on 2.4 GHz.
- **A channel the Pi cannot share:** turn the hotspot off and on.
- **Refused:** enter the password again.
- **The Pi's Wi-Fi is gone:** unplug the Pi for 10 seconds. If it happens again, connect by
  cable, run `tools/certd-install.sh phone off`, and please report it.

The Pi stores a key made from the password, which opens only that hotspot. The password itself is
not stored. The phone and the car share one radio, so video may be less smooth than without it.
How it works: [services/phonewifi](services/phonewifi/README.md).

## Certificates and trust

Certificates come from Google Trust Services through a small service run by this fork's
maintainer ([source](services/names/worker.js)). Each Pi makes its own private key and never
sends it; the service only passes on the Pi's signing request. It keeps that request's hash,
the certificate, dates, and a one-way code made from your internet address to limit abuse,
for about a week. It never receives your screen or your traffic. If the service ever stops,
your certificate will no longer renew.

**Because the address is shared, anyone who installs this can get a certificate for it.** To
use that against you, they would have to be on your Pi's Wi-Fi, or get your car to join a
fake copy of it. Use a strong Wi-Fi password, or your own address if you prefer not to share.

To use a DuckDNS name or your own domain instead, see [services/certd](services/certd/README.md).
To update, download this repository again and run `install` again. A DuckDNS name or your own
domain is kept; an older random `dashperch.com` address becomes `car.dashperch.com`.
To go back: turn **Phone Wi-Fi** off if you use it, run `tools/certd-install.sh uninstall`, then
reboot.

## Report a result

Please [open an issue](../../issues/new/choose) whether it worked or not. Never post
access tokens. Report security problems [privately](SECURITY.md).

## Licence

The Tesla Android project [publishes its software](https://github.com/tesla-android/android-raspberry-pi)
under the [GPL-3.0](LICENSE), and the changes here are under the same licence. Third-party
files that came with the original project, such as `AutoKit.apk`, keep their own terms.
Source for every program added here is in this repository, and automated checks confirm that
the ready-made `tesla-android-certd` and `tesla-android-phonewifi` match it.
