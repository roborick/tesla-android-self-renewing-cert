// Free names for Tesla Android devices, on Cloudflare Workers.
//
//   POST   /v1/certificates {csr}                 -> 200 {chain} | 202 ask again soon
//          A certificate for the shared address SHARED.BASE. The device keeps its key.
//   POST   /v1/names                              -> 201 {domain, token}
//   PUT    /v1/challenge {host, value} + Bearer   -> 204  publish an ACME DNS record
//   DELETE /v1/challenge {host} + Bearer          -> 204  remove it
//
// A device can only write its own two _acme-challenge TXT records. It never sends its
// certificate key here, and it cannot choose the address its name points to.
// Bindings: DB (D1, schema.sql), DNS_TOKEN (secret), ZONE_ID, BASE.
// For certificates: ACME_DIRECTORY, ACME_KID, ACME_KEY (secret), made by register.mjs.

const LETTERS = 'abcdefghjkmnpqrstuvwxyz23456789' // no i, l, o, 0 or 1
const HOSTS = { '': '', fullscreen: 'fullscreen.' }
const DAY = 86400
// Let's Encrypt allows 50 new names a week for one domain; renewals do not count.
const NEW_PER_WEEK = 45
const NEW_PER_ADDRESS_PER_DAY = 3
const WRITES_PER_DAY = 30
const SHARED = 'car'
const CERTS_PER_ADDRESS_PER_DAY = 10
const CERTS_PER_DAY = 1500
const DNS_SETTLE = 20 // seconds between publishing a record and asking the CA to look

const now = () => Math.floor(Date.now() / 1000)
const json = (status, body) => Response.json(body, { status, headers: { 'cache-control': 'no-store' } })
const hex = (buf) => [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, '0')).join('')
const sha256 = async (s) => hex(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(s)))

function randomName(length = 6) {
  let out = ''
  while (out.length < length) {
    for (const b of crypto.getRandomValues(new Uint8Array(16))) {
      if (b < 248 && out.length < length) out += LETTERS[b % 31] // 248 = 8 * 31, so no bias
    }
  }
  return out
}

// One home or phone usually holds a whole IPv6 /64, so count that as one address.
function network(ip) {
  if (!ip.includes(':')) return ip
  const [head, tail] = ip.split('::')
  const left = head ? head.split(':') : []
  const right = tail ? tail.split(':') : []
  const zeros = tail === undefined ? 0 : 8 - left.length - right.length
  return [...left, ...Array(Math.max(zeros, 0)).fill('0'), ...right].slice(0, 4).map((g) => parseInt(g, 16)).join(':')
}

async function dns(env, method, path, body) {
  const r = await fetch(`${env.CF_API ?? 'https://api.cloudflare.com/client/v4'}/zones/${env.ZONE_ID}/dns_records${path}`, {
    method,
    headers: { authorization: `Bearer ${env.DNS_TOKEN}`, 'content-type': 'application/json' },
    body: body && JSON.stringify(body),
  })
  if (method === 'DELETE' && r.status === 404) return null
  const out = await r.json()
  if (!r.ok || !out.success) throw new Error(`dns ${method} ${r.status} ${JSON.stringify(out.errors)}`)
  return out.result
}

async function register(request, env) {
  const t = now()
  const ip = network(request.headers.get('cf-connecting-ip') || '')
  // Keyed with a secret so the stored value cannot be turned back into an address.
  const who = await sha256(`${env.DNS_TOKEN}|${ip}|${Math.floor(t / DAY)}`)
  const token = hex(crypto.getRandomValues(new Uint8Array(32)))
  const name = randomName()
  // One statement, so parallel requests cannot pass the limits together.
  const r = await env.DB.prepare(
    `INSERT INTO names (name, token_hash, who, created)
     SELECT ?1, ?2, ?3, ?4
     WHERE (SELECT count(*) FROM names WHERE created > ?4 - ${7 * DAY}) < ${NEW_PER_WEEK}
       AND (SELECT count(*) FROM names WHERE who = ?3) < ${NEW_PER_ADDRESS_PER_DAY}`,
  ).bind(name, await sha256(token), who, t).run()
  if (!r.meta.changes) return json(429, { error: 'No new names right now. Try again tomorrow, or use DuckDNS.' })
  return json(201, { domain: `${name}.${env.BASE}`, token })
}

async function challenge(request, env) {
  const token = (request.headers.get('authorization') || '').replace(/^Bearer /, '')
  if (!/^[0-9a-f]{64}$/.test(token)) return json(401, { error: 'bad token' })
  const row = await env.DB.prepare('SELECT name FROM names WHERE token_hash = ?1').bind(await sha256(token)).first()
  if (!row) return json(401, { error: 'bad token' })

  const text = await request.text()
  if (text.length > 512) return json(413, { error: 'too large' })
  let body
  try {
    body = JSON.parse(text)
  } catch {
    body = null
  }
  const host = body?.host
  if (typeof host !== 'string' || !Object.hasOwn(HOSTS, host)) return json(400, { error: 'bad host' })
  const put = request.method === 'PUT'
  // An ACME DNS value is always a SHA-256 in unpadded base64url.
  if (put && !(typeof body.value === 'string' && /^[A-Za-z0-9_-]{43}$/.test(body.value))) {
    return json(400, { error: 'bad value' })
  }

  if (put) {
    const day = Math.floor(now() / DAY)
    const ok = await env.DB.prepare(
      `UPDATE names SET writes = CASE WHEN day = ?2 THEN writes + 1 ELSE 1 END, day = ?2, last_used = ?3
       WHERE name = ?1 AND (day IS NOT ?2 OR writes < ${WRITES_PER_DAY})`,
    ).bind(row.name, day, now()).run()
    if (!ok.meta.changes) return json(429, { error: 'Too many requests today.' })
  }

  const old = await env.DB.prepare('SELECT record_id FROM records WHERE name = ?1 AND host = ?2')
    .bind(row.name, host).all()
  for (const { record_id } of old.results) {
    await dns(env, 'DELETE', `/${record_id}`)
    await env.DB.prepare('DELETE FROM records WHERE record_id = ?1').bind(record_id).run()
  }
  if (put) {
    const rec = await dns(env, 'POST', '', {
      type: 'TXT',
      name: `_acme-challenge.${HOSTS[host]}${row.name}.${env.BASE}`,
      content: `"${body.value}"`,
      ttl: 60,
      comment: 'device certificate',
    })
    await env.DB.prepare('INSERT INTO records (record_id, name, host, created) VALUES (?1, ?2, ?3, ?4)')
      .bind(rec.id, row.name, host, now()).run()
  }
  return new Response(null, { status: 204 })
}

const b64url = (bytes) => btoa(String.fromCharCode(...new Uint8Array(bytes))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
const text64 = (v) => b64url(new TextEncoder().encode(typeof v === 'string' ? v : JSON.stringify(v)))

// A small ACME client (RFC 8555) for one existing account.
async function acmeClient(env) {
  const directory = await (await fetch(env.ACME_DIRECTORY)).json()
  const jwk = JSON.parse(env.ACME_KEY)
  const key = await crypto.subtle.importKey('jwk', jwk, { name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign'])
  // Members in this order, as RFC 7638 requires.
  const thumbprint = b64url(await crypto.subtle.digest('SHA-256',
    new TextEncoder().encode(JSON.stringify({ crv: jwk.crv, kty: jwk.kty, x: jwk.x, y: jwk.y }))))
  let nonce
  // No payload means a read ("POST as GET").
  const post = async (url, payload, retry = true) => {
    nonce ??= (await fetch(directory.newNonce, { method: 'HEAD' })).headers.get('replay-nonce')
    const head = text64({ alg: 'ES256', kid: env.ACME_KID, nonce, url })
    const body = payload === undefined ? '' : text64(payload)
    const sig = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, key, new TextEncoder().encode(`${head}.${body}`))
    const r = await fetch(url, {
      method: 'POST',
      headers: { 'content-type': 'application/jose+json', 'user-agent': 'dashperch-names' },
      body: JSON.stringify({ protected: head, payload: body, signature: b64url(sig) }),
    })
    nonce = r.headers.get('replay-nonce') ?? undefined
    if (r.ok) return r
    const problem = await r.text()
    if (retry && problem.includes('badNonce')) return post(url, payload, false)
    throw new Error(`acme ${r.status} ${problem.slice(0, 500)}`)
  }
  return { directory, thumbprint, post }
}

async function removeTxt(env, where, value) {
  const old = await env.DB.prepare(`SELECT record_id FROM txt WHERE ${where} LIMIT 40`).bind(value).all()
  for (const { record_id } of old.results) {
    await dns(env, 'DELETE', `/${record_id}`)
    await env.DB.prepare('DELETE FROM txt WHERE record_id = ?1').bind(record_id).run()
  }
}

// Move an order one step on. Returns the certificate chain once there is one.
async function advance(env, id, csr, row) {
  const acme = await acmeClient(env)
  const domain = `${SHARED}.${env.BASE}`
  if (!row.order_url) {
    const r = await acme.post(acme.directory.newOrder, {
      identifiers: [domain, `fullscreen.${domain}`].map((value) => ({ type: 'dns', value })),
    })
    row.order_url = r.headers.get('location')
    await env.DB.prepare('UPDATE certs SET order_url = ?2 WHERE id = ?1').bind(id, row.order_url).run()
  }
  let order = await (await acme.post(row.order_url)).json()
  if (order.status === 'pending') {
    const waiting = []
    for (const url of order.authorizations) {
      const z = await (await acme.post(url)).json()
      if (z.status !== 'pending') continue
      const ch = z.challenges.find((c) => c.type === 'dns-01')
      if (ch?.status === 'pending') waiting.push({ name: `_acme-challenge.${z.identifier.value}`, ch })
    }
    if (!row.published) {
      // Claimed first, so a second request for the same order cannot publish twice.
      const mine = await env.DB.prepare('UPDATE certs SET published = ?2 WHERE id = ?1 AND published IS NULL').bind(id, now()).run()
      if (!mine.meta.changes) return null
      for (const { name, ch } of waiting) {
        const value = b64url(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(`${ch.token}.${acme.thumbprint}`)))
        try {
          const rec = await dns(env, 'POST', '', { type: 'TXT', name, content: `"${value}"`, ttl: 60, comment: 'shared certificate' })
          await env.DB.prepare('INSERT INTO txt (record_id, cert, created) VALUES (?1, ?2, ?3)').bind(rec.id, id, now()).run()
        } catch (e) {
          // Two orders can share one challenge; then the record is already there.
          if (!String(e).includes('81058')) throw e
        }
      }
    } else if (now() - row.published >= (env.DNS_SETTLE ?? DNS_SETTLE)) {
      for (const { ch } of waiting) await acme.post(ch.url, {})
    }
    return null
  }
  // The CA refuses a request whose names differ from the order's, so it needs no check here.
  if (order.status === 'ready') order = await (await acme.post(order.finalize, { csr })).json()
  if (order.status === 'invalid') throw new Error(`order invalid ${JSON.stringify(order.error ?? '')}`)
  if (order.status !== 'valid') return null
  return (await acme.post(order.certificate)).text()
}

async function certificate(request, env) {
  const text = await request.text()
  if (text.length > 4096) return json(413, { error: 'too large' })
  let csr
  try {
    csr = JSON.parse(text)?.csr
  } catch {
    csr = null
  }
  if (typeof csr !== 'string' || !/^MI[A-Za-z0-9_-]{200,3000}$/.test(csr)) return json(400, { error: 'bad csr' })
  const id = await sha256(csr)
  const t = now()
  const day = Math.floor(t / DAY)
  const who = await sha256(`${env.DNS_TOKEN}|${network(request.headers.get('cf-connecting-ip') || '')}|${day}`)
  const added = await env.DB.prepare(
    `INSERT INTO certs (id, who, day, created)
     SELECT ?1, ?2, ?3, ?4
     WHERE NOT EXISTS (SELECT 1 FROM certs WHERE id = ?1)
       AND (SELECT count(*) FROM certs WHERE day = ?3) < ${CERTS_PER_DAY}
       AND (SELECT count(*) FROM certs WHERE who = ?2) < ${CERTS_PER_ADDRESS_PER_DAY}`,
  ).bind(id, who, day, t).run()
  const row = await env.DB.prepare('SELECT * FROM certs WHERE id = ?1').bind(id).first()
  if (!row) return json(429, { error: 'Too many certificates today. Try again tomorrow.' })
  if (row.chain) return json(200, { chain: row.chain })
  if (row.failed) return json(409, { error: 'This request failed. Start again with a new one.' })
  // Another request is creating this order right now.
  if (!row.order_url && !added.meta.changes) return json(202, { retry: 10 })
  let chain
  try {
    chain = await advance(env, id, csr, row)
  } catch (e) {
    await env.DB.prepare('UPDATE certs SET failed = 1 WHERE id = ?1 AND chain IS NULL').bind(id).run()
    throw e
  }
  if (!chain) return json(202, { retry: 10 })
  await env.DB.prepare('UPDATE certs SET chain = ?2, failed = 0 WHERE id = ?1').bind(id, chain).run()
  // A leftover record is harmless and the hourly job removes it.
  await removeTxt(env, 'cert = ?1', id).catch((e) => console.error(String(e)))
  return json(200, { chain })
}

export default {
  async fetch(request, env) {
    const { pathname } = new URL(request.url)
    try {
      if (pathname === '/v1/certificates' && request.method === 'POST') return await certificate(request, env)
      if (pathname === '/v1/names' && request.method === 'POST') return await register(request, env)
      if (pathname === '/v1/challenge' && ['PUT', 'DELETE'].includes(request.method)) return await challenge(request, env)
      if (pathname === '/') {
        return new Response('Free names for Tesla Android devices.\nhttps://github.com/roborick/tesla-android-self-renewing-cert\n')
      }
      return json(404, { error: 'not found' })
    } catch (e) {
      console.error(String(e))
      return json(502, { error: 'Temporary problem. Try again later.' })
    }
  },

  // Remove records left behind by a device that lost power during a renewal.
  async scheduled(_event, env) {
    await env.DB.prepare('DELETE FROM certs WHERE created < ?1').bind(now() - 7 * DAY).run()
    await removeTxt(env, 'created < ?1', now() - 3600)
    const old = await env.DB.prepare('SELECT record_id FROM records WHERE created < ?1 LIMIT 40').bind(now() - 3600).all()
    for (const { record_id } of old.results) {
      await dns(env, 'DELETE', `/${record_id}`)
      await env.DB.prepare('DELETE FROM records WHERE record_id = ?1').bind(record_id).run()
    }
  },
}
