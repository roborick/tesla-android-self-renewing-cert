# certd

Keeps the web server's certificate valid on the device, so a release never expires. It uses
the shared address `car.dashperch.com` by default, or a DuckDNS name or a domain you own.

**At boot,** `prepare` runs before the hotspot and web server. It always leaves a
certificate lighttpd can load (self-signed if there is nothing better), and writes the
host names into lighttpd's config, the fullscreen redirect page and the hotspot's DNS.

**While running,** `run` renews when a third of the lifetime is left. Ownership is proved
with a temporary DNS record, so nothing needs to reach the Pi from outside. The new certificate is used from the next
boot, or at once if the old one has under 3 days left.

## Default: the shared address, no account

With `-free-name`, an unconfigured device uses `car.dashperch.com`. It makes its own key and
posts a signing request to `api.dashperch.com/v1/certificates` until the certificate is
ready. The service holds the certificate authority account and publishes the DNS records, so
the device stores no token. The code is in [services/names](../names/worker.js); the account
is made once with [register.mjs](../names/register.mjs).
`http://device.teslaandroid.com` forwards to the address once it has a certificate.

Certificates for a DuckDNS name or your own domain come from Let's Encrypt, directly.

## Setup with DuckDNS

1. Sign in at https://www.duckdns.org and add a name, such as `myname`.
2. `tools/certd-install.sh install myname.duckdns.org`, then paste the token shown on
   that page.

certd points the name at `104.248.101.213`, the address the Pi intercepts on its own
hotspot. The token controls only the names in that DuckDNS account.

## Setup with your own domain

1. The domain must use Cloudflare DNS. Pick a name such as `car.example.com`.
2. Add DNS-only (grey cloud) A records for `car.example.com` and
   `fullscreen.car.example.com` pointing to `104.248.101.213`. The Pi intercepts that
   address on its own hotspot. Outside the hotspot it is not your server.
3. Create an API token with **Zone > DNS > Edit** on that one zone.
4. `tools/certd-install.sh install car.example.com <zone id>`

Anyone with the Pi's storage can read the token, which can edit every record in that
zone. Prefer a domain that hosts nothing else.

Files are in `/data/vendor/tesla-android/certd`: `config.json`, `dns.token`,
`current.pem`, `next.pem`, `account.pem`.

## Tests and build

- `go test ./...`
- `integration/run.sh`: a real ACME server (Pebble) plus this repo's lighttpd config
- `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -buildvcs=false -trimpath -ldflags="-s -w -buildid=" -o prebuilt/tesla-android-certd .`
