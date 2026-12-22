// Free names for Tesla Android devices, on Cloudflare Workers.
//
//   POST   /v1/names                              -> 201 {domain, token}
//   PUT    /v1/challenge {host, value} + Bearer   -> 204  publish an ACME DNS record
//   DELETE /v1/challenge {host} + Bearer          -> 204  remove it
//
// A device can only write its own two _acme-challenge TXT records. It never sends its
// certificate key here, and it cannot choose the address its name points to.
// Bindings: DB (D1, schema.sql), DNS_TOKEN (secret), ZONE_ID, BASE.

const LETTERS = 'abcdefghjkmnpqrstuvwxyz23456789' // no i, l, o, 0 or 1
const HOSTS = { '': '', fullscreen: 'fullscreen.' }
const DAY = 86400
// Let's Encrypt allows 50 new names a week for one domain; renewals do not count.
const NEW_PER_WEEK = 45
const NEW_PER_ADDRESS_PER_DAY = 3
const WRITES_PER_DAY = 30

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
  const r = await fetch(`https://api.cloudflare.com/client/v4/zones/${env.ZONE_ID}/dns_records${path}`, {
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

export default {
  async fetch(request, env) {
    const { pathname } = new URL(request.url)
    try {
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
    const old = await env.DB.prepare('SELECT record_id FROM records WHERE created < ?1 LIMIT 40').bind(now() - 3600).all()
    for (const { record_id } of old.results) {
      await dns(env, 'DELETE', `/${record_id}`)
      await env.DB.prepare('DELETE FROM records WHERE record_id = ?1').bind(record_id).run()
    }
  },
}
