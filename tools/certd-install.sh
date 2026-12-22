#!/usr/bin/env bash
# Install the self-renewing certificate and the other fixes on a Pi that already runs Tesla Android
# 2026.22.1, without reflashing. Run from a computer that can reach the Pi by adb.
#
#   tools/certd-install.sh check
#   tools/certd-install.sh install                       (free address, no account needed)
#   tools/certd-install.sh install <name>.duckdns.org
#   tools/certd-install.sh install <domain> <cloudflare-zone-id>
#   tools/certd-install.sh status
#   tools/certd-install.sh uninstall
#
# The DuckDNS or Cloudflare token is read from a hidden prompt, never from the command line.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
state=/data/vendor/tesla-android/certd
backup=/data/vendor/tesla-android/certd-backup
rc=/vendor/etc/init/init.tesla-android.rc
conf=/vendor/tesla-android/lighttpd/lighttpd.conf
shared=/vendor/tesla-android/lighttpd/www-default/beta/js/core/shared.js
www=/vendor/tesla-android/lighttpd/www-default
die() { echo "error: $*" >&2; exit 1; }
sh_() { adb shell "$1" < /dev/null; }
hash_of() { if command -v sha256sum > /dev/null; then sha256sum; else shasum -a 256; fi | cut -d' ' -f1; }
dev_hash() { sh_ "sha256sum $1 2>/dev/null" | cut -d' ' -f1; }
# device path : file in this repo : sha256 in upstream 2026.22.1, the only version supported
files=("$rc:init/init.tesla-android.rc:25653554362924ed58bcdb6fd3bed87fafaadbbec2d8f7d1b7f34ec57154192d"
  "$conf:services/lighttpd/lighttpd.conf:9af1bebecf92d9ed0ac7f5ddec54b76fa27679afb76e32cfd2e835ca89e52c9a"
  "$shared:services/lighttpd/www-default/beta/js/core/shared.js:afa65f552c8d261b7a24760a1d5c057e93daf5f1f136c08fa31ab55a86076bce"
  "$www/h264WebCodecs.js:services/lighttpd/www-default/h264WebCodecs.js:97c8a9ffeb0c2bc2fed42a6f7774434687334bb51a3289fd61ea4a8cf379f144"
  "$www/h264WebCodecsWorker.js:services/lighttpd/www-default/h264WebCodecsWorker.js:c2809135d79155111ad47c120c2e6c976716da7aa9eb6fcd433929be99e1679b")
programs=(tesla-android-configuration-manager tesla-android-virtual-touchscreen)

connect() {
  adb get-state > /dev/null 2>&1 || die "adb needs exactly one connected Pi; see: adb devices"
  adb root > /dev/null; adb wait-for-device
  [ "$(sh_ 'id -u' | tr -d '\r')" = 0 ] || die "adb is not root on this image"
}
check() {
  connect
  local f d src sum dev p
  for f in "${files[@]}"; do
    IFS=: read -r d src sum <<< "$f"
    dev=$(dev_hash "$d")
    if [ "$dev" = "$sum" ]; then echo "stock    $d"
    elif [ "$dev" = "$(hash_of < "$repo/$src")" ]; then echo "patched  $d"
    elif [ "$(dev_hash "$backup/$(basename "$d")")" = "$sum" ]; then echo "older    $d"
    else die "$d is neither the 2026.22.1 file nor ours; not touching it"; fi
  done
  for p in "${programs[@]}"; do
    sh_ "[ -x /system/bin/$p ]" || die "/system/bin/$p is missing; is this Tesla Android?"
  done
}
# Copy a stock file aside once. The rename means a power cut cannot leave half a backup.
keep() { sh_ "[ -f $2 ] || { cp $1 $2.tmp && sync && mv $2.tmp $2; }" || die "could not back up $1"; }
writable() {
  local t='touch /vendor/.rw /system/bin/.rw && rm /vendor/.rw /system/bin/.rw'
  sh_ "$t" > /dev/null 2>&1 && return
  # After a reboot the writable layer is there, but locked.
  sh_ "grep -q '^overlay /vendor ' /proc/mounts && mount -o remount,rw /vendor && mount -o remount,rw /system" > /dev/null 2>&1 || true
  sh_ "$t" > /dev/null 2>&1 && return
  adb push "$repo/tools/certd-remount.sh" /data/local/tmp/certd-remount.sh > /dev/null
  sh_ "sh /data/local/tmp/certd-remount.sh; r=\$?; rm -f /data/local/tmp/certd-remount.sh; exit \$r" ||
    die "could not make /vendor and /system writable; nothing was changed"
  sh_ "$t" > /dev/null 2>&1 && return
  echo "The Pi has to restart once before anything can be installed: adb reboot"
  echo "Then connect adb again (wireless debugging may need switching on again) and repeat this command."
  exit 3
}
case "${1:-}" in
  check) check ;;
  install)
    config=""
    if [ -n "${2:-}" ]; then
      [[ "$2" =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$ ]] || die "give a lower-case domain, such as car.example.com"
      [[ "$2" != *.dashperch.com ]] || die "to get or keep a free address, run install without a name"
      config=$(printf '{"domain":"%s"}' "$2"); ask="DuckDNS token"
    fi
    if [ -n "$config" ] && [[ "$2" != *.duckdns.org ]]; then
      [[ "${3:-}" =~ ^[0-9a-f]{32}$ ]] || die "give the 32-character Cloudflare zone ID"
      config=$(printf '{"domain":"%s","cloudflare_zone_id":"%s"}' "$2" "$3")
      ask="Cloudflare API token (Zone > DNS > Edit, this zone only)"
    fi
    check; writable
    if [ -n "$config" ]; then
      read -rsp "$ask: " token; echo
      [ -n "$token" ] || die "no token"
    fi
    sh_ "mkdir -p $state $backup && chmod 700 $state $backup"
    if [ -n "$config" ]; then
      printf '%s\n' "$config" | adb shell "umask 077; cat > $state/config.json"
      printf '%s' "$token" | adb shell "umask 077; cat > $state/dns.token"
    fi
    adb push "$repo/services/certd/prebuilt/tesla-android-certd" /vendor/bin/tesla-android-certd > /dev/null
    sh_ 'chmod 755 /vendor/bin/tesla-android-certd'
    sh_ "/vendor/bin/tesla-android-certd prepare" || die "certd does not run on this Pi; nothing else was changed"
    for f in "${files[@]}"; do
      IFS=: read -r d src sum <<< "$f"; b=$backup/$(basename "$d")
      keep "$d" "$b"
      [ "$(dev_hash "$b")" = "$sum" ] || die "the backup $b is not the stock file; not going further"
      adb push "$repo/$src" "$d" > /dev/null
      sh_ "chmod 644 $d"
    done
    # A running program cannot be overwritten, so replace it by name.
    for p in "${programs[@]}"; do
      keep "/system/bin/$p" "$backup/$p"
      adb push "$repo/services/companions/prebuilt/$p" "/system/bin/$p.new" > /dev/null
      sh_ "chmod 755 /system/bin/$p.new && chown root:shell /system/bin/$p.new && mv /system/bin/$p.new /system/bin/$p"
    done
    sh_ sync
    # Without a domain the Pi asks for a free one. If it is offline now, it asks again after the reboot.
    if [ -z "$config" ]; then
      if name=$(sh_ "/vendor/bin/tesla-android-certd register"); then
        echo "Your Pi's address: https://$(tr -d '\r' <<< "$name")"
      else
        echo "No free address yet; the reason is above. The Pi asks again after the reboot."
      fi
    fi
    echo "Installed. Reboot the Pi with internet connected, wait 5 minutes, then run: $0 status" ;;
  status)
    connect
    sh_ "/vendor/bin/tesla-android-certd status; echo web server: \$(getprop init.svc.lighttpd); date; tail -n 15 $state/certd.log" ;;
  uninstall)
    connect
    for f in "${files[@]}"; do
      IFS=: read -r d src sum <<< "$f"
      [ "$(dev_hash "$backup/$(basename "$d")")" = "$sum" ] || die "no good backup of $d; nothing was changed"
    done
    for p in "${programs[@]}"; do
      sh_ "[ -s $backup/$p ]" || die "no backup of $p; nothing was changed"
    done
    writable
    for f in "${files[@]}"; do
      d=${f%%:*}; b=$backup/$(basename "$d")
      sh_ "cp $b $d && chmod 644 $d" || die "could not restore $d; run uninstall again"
    done
    for p in "${programs[@]}"; do
      sh_ "cp $backup/$p /system/bin/$p.new && chmod 755 /system/bin/$p.new && chown root:shell /system/bin/$p.new && mv /system/bin/$p.new /system/bin/$p" || die "could not restore $p; run uninstall again"
    done
    sh_ "rm -f /vendor/bin/tesla-android-certd; rm -rf $state; sync"
    echo "Stock files restored. Reboot the Pi." ;;
  *) awk 'NR>1 && /^#/ {sub(/^# ?/, ""); print; next} NR>1 {exit}' "$0"; exit 2 ;;
esac
