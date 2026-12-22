#!/system/bin/sh
# Runs on the Pi, as root, from certd-install.sh: give /system and /vendor a writable layer.
#
# Tesla Android reports itself as a locked Pixel 5, so Android's "remount" refuses to run even
# though the Pi's bootloader says it is unlocked. Show the bootloader's real answer to this one
# command only. The rest of the system keeps seeing the usual value.
name=ro.boot.verifiedbootstate
{ tr ' ' '\n' < /proc/cmdline; tr -d ' "' < /proc/bootconfig; } 2> /dev/null |
  grep -qx "androidboot.verifiedbootstate=orange" || { echo "this Pi's bootloader is not unlocked"; exit 1; }
seen=$(getprop $name)
[ "$seen" = orange ] && exec remount
[ "$seen" = green ] || { echo "unexpected $name: $seen"; exit 1; }

context=$(getprop -Z $name)
export props="/dev/__properties__/$context" copy=/data/local/tmp/certd-props name
trap 'rm -f $copy' EXIT
cp "$props" $copy || exit 1
# Each entry is a 4-byte serial (its top byte is the value's length), a 92-byte value, then the name.
at=$(grep -abo "$name" $copy | cut -d: -f1)
case "$at" in '' | *[!0-9]*) echo "cannot read $props"; exit 1 ;; esac
printf 'orange\0' | dd of=$copy bs=1 seek=$((at - 92)) conv=notrunc 2> /dev/null
printf '\006' | dd of=$copy bs=1 seek=$((at - 93)) conv=notrunc 2> /dev/null
chown root:root $copy && chmod 444 $copy && chcon "$context" $copy || exit 1

# A private set of mounts, so nothing here reaches the running system.
unshare -m sh -c '
  mount -o rprivate none / || exit 1
  ! grep -E " (/|/dev|/system|/vendor|/data) " /proc/self/mountinfo | grep -q " shared:" || exit 1
  mount -o bind $copy "$props" || exit 1
  [ "$(getprop $name)" = orange ] || exit 1
  remount
'
