// Create the ACME account the name service uses. Run once per certificate authority:
//   node register.mjs <directory-url> <new-key-file> [<contact-email> [<eab-file>]]
// Running it accepts the authority's subscriber agreement, linked in its directory.
// The EAB file holds {"keyId", "b64MacKey"}, as printed by
//   gcloud publicca external-account-keys create --format=json
// Prints the account URL (ACME_KID). The key file is the ACME_KEY secret.
import { readFileSync, writeFileSync } from 'node:fs'

const [directoryUrl, keyFile, contact, eabFile] = process.argv.slice(2)
const b64url = (b) => Buffer.from(b).toString('base64url')
const enc = (v) => b64url(JSON.stringify(v))
const { subtle } = crypto

const pair = await subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
const priv = await subtle.exportKey('jwk', pair.privateKey)
const jwk = { crv: priv.crv, kty: priv.kty, x: priv.x, y: priv.y }
writeFileSync(keyFile, JSON.stringify({ ...jwk, d: priv.d }), { mode: 0o600, flag: 'wx' })

const directory = await (await fetch(directoryUrl)).json()
const url = directory.newAccount
const payload = { termsOfServiceAgreed: true }
if (contact) payload.contact = [`mailto:${contact}`]
if (eabFile) {
  let eab = JSON.parse(readFileSync(eabFile, 'utf8'))
  if (Array.isArray(eab)) eab = eab[0]
  const mac = await subtle.importKey('raw', Buffer.from(eab.b64MacKey, 'base64url'), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'])
  const head = enc({ alg: 'HS256', kid: eab.keyId, url })
  const body = enc(jwk)
  payload.externalAccountBinding = { protected: head, payload: body, signature: b64url(await subtle.sign('HMAC', mac, Buffer.from(`${head}.${body}`))) }
}
const nonce = (await fetch(directory.newNonce, { method: 'HEAD' })).headers.get('replay-nonce')
const head = enc({ alg: 'ES256', jwk, nonce, url })
const body = enc(payload)
const signature = b64url(await subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, pair.privateKey, Buffer.from(`${head}.${body}`)))
const r = await fetch(url, {
  method: 'POST',
  headers: { 'content-type': 'application/jose+json' },
  body: JSON.stringify({ protected: head, payload: body, signature }),
})
if (!r.ok) {
  console.error(r.status, await r.text())
  process.exit(1)
}
console.log(r.headers.get('location'))
