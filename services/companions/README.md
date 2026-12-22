# Rebuilt companion programs

Two Tesla Android programs with bug fixes, built with the Android NDK so they can be
installed on a stock 2026.22.1 image. Everything in this folder is GPL-3.0; see the
`LICENSE` files. cJSON and cpp-httplib carry their own MIT notices.

| Folder | Based on |
| --- | --- |
| `configuration-manager` | `akmarinov/android-external-tesla-android-configuration-manager` at `31a23e9`, a fork of tesla-android |
| `virtual-touchscreen` | `akmarinov/android-external-tesla-android-virtual-touchscreen` at `7902b3c`, a fork of tesla-android |
| `virtual-touchscreen/libws` | `tesla-android/android-external-libws` at `8d2e2f2` |

Fixes by akmarinov: the display no longer restarts when its settings have not changed,
the hotspot start is retried, the touch service no longer crashes when its device cannot be
opened, and it no longer creates an ordinary file in place of a missing device.

Changes made here (December 2026): the settings API listens only on the Pi itself, no
longer allows every web site, and no longer exits when it cannot read the serial number,
USB list or a network interface. The touch service also listens only on the Pi itself.

Build: `ANDROID_NDK=<path to r27> ./build.sh`
