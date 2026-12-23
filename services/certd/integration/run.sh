#!/usr/bin/env bash
# End-to-end test: certd against a real ACME server (Pebble), then this repo's
# lighttpd.conf serving the result. Needs Docker. Touches nothing outside it.
set -euo pipefail
repo=$(cd "$(dirname "$0")/../../.." && pwd)
net="certd-it"
all="it-dns it-ca it-pi it-names"
cleanup() { docker rm -f $all > /dev/null 2>&1 || true; docker network rm $net > /dev/null 2>&1 || true; }
trap cleanup EXIT
cleanup
fail() { echo "FAIL: $*"; docker logs it-ca 2>&1 | awk 'END{print}'; exit 1; }
ok() { echo "ok   $*"; }
pi() { docker exec it-pi sh -c "$1"; }

docker network create $net > /dev/null
docker run -d --name it-dns --network $net ghcr.io/letsencrypt/pebble-challtestsrv:latest > /dev/null
docker run -d --name it-ca --network $net -e PEBBLE_VA_NOSLEEP=1 ghcr.io/letsencrypt/pebble:latest \
  -config test/config/pebble-config.json -dnsserver it-dns:8053 > /dev/null

docker build -q -t certd-it-pi - > /dev/null << 'EOF'
FROM golang:1.26-alpine AS go
FROM debian:bookworm-slim
RUN apt-get update -qq && apt-get install -yqq lighttpd lighttpd-mod-openssl curl openssl python3 procps > /dev/null
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:/usr/bin:/bin:/usr/sbin:/sbin
EOF
docker run -d --name it-pi --network $net -v certd-gomod:/root/go/pkg/mod certd-it-pi sleep 3600 > /dev/null
pi "mkdir -p /src /vendor/tesla-android /data/vendor/tesla-android/lighttpd /data/vendor/tesla-android/certd"
COPYFILE_DISABLE=1 tar -C "$repo/services/certd" --exclude prebuilt -cf - . | docker exec -i it-pi tar -C /src -xf - 2> /dev/null
COPYFILE_DISABLE=1 tar -C "$repo/services" -cf - lighttpd/lighttpd.conf lighttpd/www-default lighttpd/www-redirect \
  | docker exec -i it-pi tar -C /vendor/tesla-android -xf - 2> /dev/null
docker cp it-ca:/test/certs/pebble.minica.pem - | docker exec -i it-pi tar -C / -xf -
pi "cd /src && CGO_ENABLED=0 go build -o /certd . && CGO_ENABLED=0 go build -o /fakecf ./integration/fakecf"
docker exec -d it-pi sh -c '/fakecf http://it-dns:8055 > /fakecf.log 2>&1'
docker exec -d it-pi python3 -c '
from http.server import *
class H(BaseHTTPRequestHandler):
    def do_GET(s): s.send_response(200); s.end_headers(); s.wfile.write(b"backend")
HTTPServer(("127.0.0.1", 8081), H).serve_forever()'
docker exec -d it-pi python3 -c '
from http.server import *
class H(BaseHTTPRequestHandler):
    def do_GET(s): s.send_response(200); s.end_headers(); s.wfile.write(b"phonewifi")
HTTPServer(("127.0.0.1", 8082), H).serve_forever()'

D=/data/vendor/tesla-android/certd
start="lighttpd -f /vendor/tesla-android/lighttpd/lighttpd.conf"
certd="/certd -restart 'pkill -x lighttpd; sleep 1; $start'"
get() { pi "curl -sS --max-time 10 --cacert /root.pem --resolve '*:443:127.0.0.1' $1"; }

pi "$certd prepare" 2> /dev/null
pi "lighttpd -tt -f /vendor/tesla-android/lighttpd/lighttpd.conf && $start" || fail "web server does not start unconfigured"
pi "curl -ksSf --resolve device.teslaandroid.com:443:127.0.0.1 https://device.teslaandroid.com/ -o /dev/null" || fail "unconfigured"
old() { pi "curl -s -o /dev/null -w '%{http_code} %{redirect_url}' -H 'Host: $1' http://127.0.0.1/"; }
[ "$(old device.teslaandroid.com)" = "200 " ] || fail "the old address forwards before there is a certificate"
ok "a fresh device starts with a placeholder certificate"

dns=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' it-dns)
ca=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' it-ca)
docker exec -i it-pi sh -c "cat > $D/config.json" << EOF
{"domain":"car.example.org","cloudflare_zone_id":"0123456789abcdef0123456789abcdef","email":"test@example.org",
 "acme_directory":"https://pebble:14000/dir","cloudflare_api":"http://127.0.0.1:8099","resolver":"$dns:8053","acme_ca_file":"/pebble.minica.pem"}
EOF
pi "curl -sS -X POST -d '{\"host\":\"pebble.\",\"addresses\":[\"$ca\"]}' http://it-dns:8055/add-a"
pi "curl -sSk https://it-ca:15000/roots/0 > /root.pem"

pi "echo bad-token > $D/dns.token; pkill -x lighttpd; sleep 1; $certd prepare 2> /dev/null; $start"
if out=$(pi "$certd once" 2>&1); then fail "a rejected token was accepted"; fi
grep -q 'Authentication error' <<< "$out" || fail "unexpected error: $out"
grep -q 'bad-token' <<< "$out" && fail "token leaked into the log"
ok "a rejected Cloudflare token gives a clear error and is not logged"

pi "echo good-token > $D/dns.token; $certd once" || fail "certificate request"
for h in car.example.org fullscreen.car.example.org; do
  [ "$(get "https://$h/api/health")" = backend ] || fail "$h does not reach the backend"
done
ok "both host names serve a trusted certificate and reach the backend"
[ "$(get "-o /dev/null -w '%{http_code}' https://car.example.org/")" = 200 ] || fail "page"
for o in https://evil.example http://car.example.org.evil.example https://carXexample.org null; do for u in api/health api/phone-wifi sockets/touchscreen sockets/gps stream; do
  [ "$(get "-o /dev/null -w '%{http_code}' -H 'Origin: $o' https://car.example.org/$u")" = 403 ] || fail "origin $o reached /$u"
done; done
for o in https://car.example.org https://fullscreen.car.example.org http://device.teslaandroid.com http://192.168.0.2; do
  [ "$(get "-H 'Origin: $o' https://car.example.org/api/health")" = backend ] || fail "origin $o was refused"
done
[ "$(get "-H 'Origin: https://car.example.org' https://car.example.org/api/phone-wifi")" = phonewifi ] || fail "phone Wi-Fi settings"
[ "$(get "https://car.example.org/api/phone-wifi/x")" = backend ] || fail "phone Wi-Fi route is too wide"
ok "other web sites cannot use the API, touch, GPS or video"
if get "https://other.example.org/" > /dev/null 2>&1; then fail "unrelated name was trusted"; fi
[ "$(pi "curl -s -H 'Host: carXexample.org' http://127.0.0.1/api/health")" != backend ] || fail "host pattern is too loose"
ok "other host names are refused"
pi "curl -s -H 'Host: youtu.be' http://127.0.0.1/ | grep -q 'https://fullscreen.car.example.org'" || fail "redirect page"
pi "grep -q '104.248.101.213 car.example.org fullscreen.car.example.org' $D/hosts" || fail "hosts"
ok "the fullscreen launcher points at the new domain"
[ "$(old device.teslaandroid.com)" = "302 https://car.example.org/" ] || fail "forwarding: $(old device.teslaandroid.com)"
[ "$(old car.example.org)" = "200 " ] || fail "the new address forwards to itself"
ok "the old address forwards to the new one once it has a certificate"
[ "$(pi "grep -c ADD /fakecf.log")" = "$(pi "grep -c DEL /fakecf.log")" ] || fail "leftover DNS records"
ok "DNS records are cleaned up"

serial() { pi "openssl x509 -in $D/current.pem -noout -serial"; }
s1=$(serial)
pi "$certd once"; [ "$(serial)" = "$s1" ] || fail "renewed a fresh certificate"
ok "a fresh certificate is not renewed again"
for v in 1.2 1.3; do pi "echo | openssl s_client -connect 127.0.0.1:443 -servername car.example.org -tls${v/./_} 2> /dev/null | grep -E '^ +Cipher|^New,'"; done
pi "stat -c '%a %n' $D/*.pem $D/dns.token" | awk '$1 != "600" && $2 !~ /token/ {bad=1} END {exit bad}' || fail "key permissions"
ok "keys are readable by root only"
# The same, on a free DuckDNS name. The changed domain takes effect at "boot".
pi "sed -i 's/car.example.org/testcar.duckdns.org/; s/\"cloudflare_zone_id\":\"[^\"]*\",//; s#\"cloudflare_api\"#\"duckdns_api\"#' $D/config.json"
pi "pkill -x lighttpd; sleep 1; $certd prepare 2> /dev/null; $start"
pi "echo bad-token > $D/dns.token"
if out=$(pi "$certd once" 2>&1); then fail "DuckDNS: a rejected token was accepted"; fi
grep -q 'update refused' <<< "$out" || fail "DuckDNS: unexpected error: $out"
pi "echo good-token > $D/dns.token; $certd once" || fail "DuckDNS certificate request"
for h in testcar.duckdns.org fullscreen.testcar.duckdns.org; do
  [ "$(get "https://$h/api/health")" = backend ] || fail "$h does not reach the backend"
done
[ "$(pi "grep DUCK /fakecf.log | grep -c 'clear=true'")" = 2 ] || fail "leftover DuckDNS records"
ok "DuckDNS: both names serve a trusted certificate, records cleaned up"

# The default: the shared address, through the real name service code.
docker run -d --name it-names --network $net --add-host "pebble:$ca" node:24-slim sleep 3600 > /dev/null
COPYFILE_DISABLE=1 tar -C "$repo/services" -cf - names certd/integration/names-server.mjs | docker exec -i it-names tar -C /srv -xf - 2> /dev/null
docker cp it-ca:/test/certs/pebble.minica.pem - | docker exec -i it-names tar -C / -xf -
nm() { docker exec -e NODE_EXTRA_CA_CERTS=/pebble.minica.pem "$@"; }
kid=$(nm it-names node /srv/names/register.mjs https://pebble:14000/dir /key.json) || fail "name service account"
pi_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' it-pi)
names_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' it-names)
nm -d it-names sh -c "node /srv/certd/integration/names-server.mjs /srv/names/worker.js /srv/names/schema.sql /key.json '$kid' https://pebble:14000/dir http://$pi_ip:8099 > /names.log 2>&1"
pi "rm -rf $D; pkill -x lighttpd; sleep 1; $certd prepare 2> /dev/null; $start"
[ "$(pi "$certd -names http://$names_ip:8098 register 2> /dev/null")" = car.dashperch.com ] || fail "shared address"
pi "pkill -x lighttpd; sleep 1; $certd prepare 2> /dev/null; $start"
pi "$certd once" || { docker exec it-names cat /names.log; fail "shared certificate request"; }
for h in car.dashperch.com fullscreen.car.dashperch.com; do
  [ "$(get "https://$h/api/health")" = backend ] || fail "$h does not reach the backend"
done
[ "$(old device.teslaandroid.com)" = "302 https://car.dashperch.com/" ] || fail "forwarding to the shared address"
pi "[ ! -e $D/dns.token ] && [ ! -e $D/account.pem ]" || fail "the shared address left credentials on the device"
s1=$(serial)
pi "rm $D/current.pem; pkill -x lighttpd; sleep 1; $certd prepare 2> /dev/null; $start; $certd once" || fail "second certificate for the same address"
[ "$(serial)" != "$s1" ] || fail "no new certificate"
[ "$(pi "grep -c 'ADD.*dashperch' /fakecf.log")" = "$(pi "grep -c 'DEL.*dashperch' /fakecf.log")" ] || fail "leftover shared DNS records"
ok "shared address: trusted certificate, own key, no account or token on the device"
echo PASS
