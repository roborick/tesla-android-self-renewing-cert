# phonewifi

Joins a phone's hotspot while the Pi's own hotspot keeps running, on the one built-in radio.
[How to use it](../../README.md#use-your-phones-internet).

**Two interfaces, one radio.** The Wi-Fi client is renamed `eth9`, and a second interface named
`wlan0` carries the hotspot. Android manages every `eth` link as a wired network, so it gives the
phone's link an address, DNS and routing, and shares it with the car, without changes to Android.

**One channel.** The radio can only be on one channel, so the hotspot moves to the phone's. The
owner's channel setting is put back as soon as the hotspot has started. Channels where radar has
priority cannot be shared. Neither can 2.4 GHz: Android asks for a 40 MHz channel there, the
driver refuses it, and the hotspot does not start. The phone has to use 5 GHz.

**Password exchange.** The Wi-Fi chip normally does this itself and gets stuck with iPhones. The
driver is loaded with `feature_disable=0x82000`, which leaves it to `wpa_supplicant`.

**Resetting the chip.** Reloading only the driver works a few times, and then the chip stops
answering. The SDIO controller is reset each time, unless it also has storage on it.

**When it fails.** It puts the normal Wi-Fi back, checks that the hotspot is running, and keeps
trying until it is. After three failed starts, also counted across restarts, it switches itself
off, so that a restart gives the normal Wi-Fi. Without the phone it looks every 10 seconds for five
minutes, then less often, because looking on all channels interrupts the car's connection.

**Access.** The settings API listens on `127.0.0.1:8082` and is reached through lighttpd, which
refuses other web sites. As with the other settings, anyone on the Pi's Wi-Fi can change it. The
API never returns the password or key.

Files are in `/data/vendor/tesla-android/phonewifi`: `config.json` (readable by root only) and
`phonewifi.log`.

Build: `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -buildvcs=false -trimpath -ldflags="-s -w -buildid=" -o prebuilt/tesla-android-phonewifi .`
with the Go version named in `.github/workflows/test.yml`.
