#!/usr/bin/env bash
# Install the self-renewing certificate and the other fixes on a Pi that already runs Tesla Android
# 2026.22.1, without reflashing. Run from a computer that can reach the Pi by adb.
#
#   tools/certd-install.sh check
#   tools/certd-install.sh install                       (car.dashperch.com, no account needed)
#   tools/certd-install.sh install <name>.duckdns.org
#   tools/certd-install.sh install <domain> <cloudflare-zone-id>
#   tools/certd-install.sh status
#   tools/certd-install.sh phone                         (use a phone's hotspot for internet)
#   tools/certd-install.sh phone off | status
#   tools/certd-install.sh uninstall
#
# The DuckDNS or Cloudflare token and the hotspot password are read from a hidden prompt, never
# from the command line.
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
# Stock digests below come from upstream commit 6e139bf (2026.22.1).
files=("$rc:init/init.tesla-android.rc:25653554362924ed58bcdb6fd3bed87fafaadbbec2d8f7d1b7f34ec57154192d"
  "$www/index.html:services/lighttpd/www-default/index.html:d00c470d41d486448157a20dd86544bf14cd9240bf6670cf3dcd82e71a61836f"
  "$www/beta/index.html:services/lighttpd/www-default/beta/index.html:42f405b430f103cbf90c658d3b77c08d6ae900c4cb93872cb435c65525520a3e"
  "$www/flutter_service_worker.js:services/lighttpd/www-default/flutter_service_worker.js:b4a6c644fda903731748e7e02b113a57e0d320afb5ce770920d8ef325e6e27b5"
  "$conf:services/lighttpd/lighttpd.conf:9af1bebecf92d9ed0ac7f5ddec54b76fa27679afb76e32cfd2e835ca89e52c9a"
  "$shared:services/lighttpd/www-default/beta/js/core/shared.js:afa65f552c8d261b7a24760a1d5c057e93daf5f1f136c08fa31ab55a86076bce"
  "$www/beta/js/display/display-renderer-manager.js:services/lighttpd/www-default/beta/js/display/display-renderer-manager.js:3d3af0beb70b56c3fefa4f6c15f6c97669d8764ad7b09dd23b38b145c8db2388"
  "$www/h264WebCodecs.js:services/lighttpd/www-default/h264WebCodecs.js:97c8a9ffeb0c2bc2fed42a6f7774434687334bb51a3289fd61ea4a8cf379f144"
  "$www/h264WebCodecsWorker.js:services/lighttpd/www-default/h264WebCodecsWorker.js:c2809135d79155111ad47c120c2e6c976716da7aa9eb6fcd433929be99e1679b"
  "$www/beta/js/settings/settings-controller.js:services/lighttpd/www-default/beta/js/settings/settings-controller.js:1a17ba2ea910a29630669cb9e943d09bb23d781bc2952c25b17df1a807aa1dbf"
  "$www/audioplayback.js:services/lighttpd/www-default/audioplayback.js:783c226c67f1fc147e1a3746044187e38730da40dcb40a6f770a7d57f278331f"
  "$www/beta/js/audio/audioplayback.js:services/lighttpd/www-default/beta/js/audio/audioplayback.js:81d4b2af32c2e327d122df59648c3604ed7d6f997acf35176690095f60aa081d")
phone=/vendor/bin/tesla-android-phonewifi
programs=(tesla-android-configuration-manager tesla-android-virtual-touchscreen)

# Keep duplicate root/beta basenames separate; preserve existing audio backup names.
saved() { case "$1" in */beta/index.html) echo "$backup/beta_index.html" ;; */beta/js/audio/*) echo "$backup/beta_js_audio_${1##*/}" ;; *) echo "$backup/${1##*/}" ;; esac; }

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
    elif [ "$(dev_hash "$(saved "$d")")" = "$sum" ]; then echo "older    $d"
    else die "$d is neither the 2026.22.1 file nor ours; not touching it"; fi
  done
  for p in "${programs[@]}"; do
    sh_ "[ -x /system/bin/$p ]" || die "/system/bin/$p is missing; is this Tesla Android?"
  done
}
# Copy a stock file aside once. The rename means a power cut cannot leave half a backup.
keep() { sh_ "[ -f $2 ] || { cp $1 $2.tmp && sync && mv $2.tmp $2; }" || die "could not back up $1"; }
# Unlocking can take two minutes and can drop the adb connection, so it runs on the Pi by itself
# and this side only asks for the result.
unlock() {
  local serial r="" t=/data/local/tmp/certd-remount
  serial=$(adb get-serialno)
  adb push "$repo/tools/certd-remount.sh" $t.sh > /dev/null
  echo "Unlocking the system files. This can take a few minutes; leave the Pi on."
  sh_ "rm -f $t.rc $t.log; setsid sh -c 'sh $t.sh > $t.log 2>&1; echo \$? > $t.rc' < /dev/null > /dev/null 2>&1 &"
  for _ in $(seq 1 75); do
    sleep 4
    [[ "$serial" != *:* ]] || adb connect "$serial" > /dev/null 2>&1 || true
    r=$(sh_ "cat $t.rc 2> /dev/null" 2> /dev/null | tr -d '\r') || true
    [ -z "$r" ] || break
  done
  [ -n "$r" ] || { echo "no answer from the Pi after 5 minutes"; return 1; }
  connect
  sh_ "cat $t.log; rm -f $t.sh $t.log $t.rc"
  [ "$r" = 0 ]
}
writable() {
  local t='touch /vendor/.rw /system/bin/.rw && rm /vendor/.rw /system/bin/.rw'
  sh_ "$t" > /dev/null 2>&1 && return
  # After a reboot the writable layer is there, but locked.
  sh_ "grep -q '^overlay /vendor ' /proc/mounts && mount -o remount,rw /vendor && mount -o remount,rw /system" > /dev/null 2>&1 || true
  sh_ "$t" > /dev/null 2>&1 && return
  unlock || die "could not make /vendor and /system writable; nothing was changed"
  sh_ "$t" > /dev/null 2>&1 && return
  echo "The Pi has to restart once before anything can be installed: adb reboot"
  echo "Then connect adb again (wireless debugging may need switching on again) and repeat this command."
  exit 3
}
# The certificate authority's rules for certificates requested on someone's behalf.
accept() {
  cat << 'NOTICE'
This Pi will use https://car.dashperch.com, an address shared by everyone who installs this.
By continuing you agree that:
  - the fork's maintainer may request a certificate for this Pi from Google Trust Services;
  - you will follow the certificate terms: https://pki.goog/GTS-SA.pdf
    (keep the private key on this Pi, and use it only for this Pi's own web page);
  - it is for a media screen, never for anything that affects driving or safety.
Anyone who installs this can get a certificate for the shared address. Use a strong Wi-Fi
password, or install with your own domain instead.
NOTICE
  local answer=""
  read -rp "Type yes to agree: " answer || true
  [ "$answer" = yes ] || die "not agreed; nothing was changed"
}
case "${1:-}" in
  check) check ;;
  install)
    config=""
    if [ -n "${2:-}" ]; then
      [[ "$2" =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$ ]] || die "give a lower-case domain, such as car.example.com"
      [[ "$2" != *.dashperch.com ]] || die "to use the free address, run install without a name"
      config=$(printf '{"domain":"%s"}' "$2"); ask="DuckDNS token"
    fi
    if [ -n "$config" ] && [[ "$2" != *.duckdns.org ]]; then
      [[ "${3:-}" =~ ^[0-9a-f]{32}$ ]] || die "give the 32-character Cloudflare zone ID"
      config=$(printf '{"domain":"%s","cloudflare_zone_id":"%s"}' "$2" "$3")
      ask="Cloudflare API token (Zone > DNS > Edit, this zone only)"
    fi
    check
    # A Pi that already has its owner's domain keeps it.
    own=$(sh_ "cat $state/config.json 2> /dev/null" | grep -o '"domain": *"[^"]*"' | grep -v 'dashperch\.com"') || true
    [ -n "$config$own" ] || accept
    writable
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
    adb push "$repo/services/phonewifi/prebuilt/tesla-android-phonewifi" "$phone.new" > /dev/null
    sh_ "chmod 755 $phone.new && mv $phone.new $phone"
    for f in "${files[@]}"; do
      IFS=: read -r d src sum <<< "$f"; b=$(saved "$d")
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
    # Without a domain the Pi uses the shared address. It gets its certificate after the reboot.
    if [ -z "$config" ]; then
      if name=$(sh_ "/vendor/bin/tesla-android-certd register"); then
        echo "Address: https://$(tr -d '\r' <<< "$name")"
      else
        echo "The address could not be set; the reason is above. The Pi tries again after the reboot."
      fi
    fi
    echo "Installed. Reboot the Pi with internet connected, wait 5 minutes, then run: $0 status" ;;
  status)
    connect
    sh_ "/vendor/bin/tesla-android-certd status; echo web server: \$(getprop init.svc.lighttpd); date; tail -n 15 $state/certd.log" ;;
  phone)
    connect
    sh_ "[ -x $phone ]" || die "run install first"
    case "${2:-}" in
      off | status) sh_ "$phone $2" ;;
      "")
        read -rp "Name of the phone's hotspot: " name
        read -rsp "Its password: " password; echo
        printf '%s\n%s\n' "$name" "$password" | adb shell "$phone set"
        echo "The Pi's Wi-Fi restarts now. See how it goes with: $0 phone status" ;;
      *) die "use: phone, phone off or phone status" ;;
    esac ;;
  uninstall)
    connect
    for f in "${files[@]}"; do
      IFS=: read -r d src sum <<< "$f"
      [ "$(dev_hash "$d")" = "$sum" ] || [ "$(dev_hash "$(saved "$d")")" = "$sum" ] ||
        die "no good backup of $d; nothing was changed"
    done
    for p in "${programs[@]}"; do
      sh_ "[ -s $backup/$p ]" || die "no backup of $p; nothing was changed"
    done
    # Switching it off can drop the adb connection, so that is a step of its own.
    if sh_ "[ ! -x $phone ] || $phone status" 2> /dev/null | grep -qE '^(starting|stopping|searching|joining|problem|connected)'; then
      die "phone Wi-Fi is on. Run: $0 phone off. Wait a minute, connect adb again, then repeat uninstall"
    fi
    writable
    for f in "${files[@]}"; do
      IFS=: read -r d src sum <<< "$f"; b=$(saved "$d")
      [ "$(dev_hash "$d")" != "$sum" ] || continue
      sh_ "cp $b $d && chmod 644 $d" || die "could not restore $d; run uninstall again"
    done
    for p in "${programs[@]}"; do
      sh_ "cp $backup/$p /system/bin/$p.new && chmod 755 /system/bin/$p.new && chown root:shell /system/bin/$p.new && mv /system/bin/$p.new /system/bin/$p" || die "could not restore $p; run uninstall again"
    done
    sh_ "rm -f /vendor/bin/tesla-android-certd; rm -rf $state; stop tesla-android-phonewifi; rm -rf $phone /data/vendor/tesla-android/phonewifi; sync"
    echo "Stock files restored. Reboot the Pi." ;;
  *) awk 'NR>1 && /^#/ {sub(/^# ?/, ""); print; next} NR>1 {exit}' "$0"; exit 2 ;;
esac
