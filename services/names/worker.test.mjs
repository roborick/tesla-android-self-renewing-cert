// node --test services/names/worker.test.mjs   (Node 24 or newer, no packages needed)
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { DatabaseSync } from 'node:sqlite'
import { beforeEach, test } from 'node:test'

const source = readFileSync(new URL('./worker.js', import.meta.url), 'utf8')
const { default: worker } = await import(`data:text/javascript,${encodeURIComponent(source)}`)
const schema = readFileSync(new URL('./schema.sql', import.meta.url), 'utf8')

let env, zone, sql, failDns
beforeEach(() => {
  sql = new DatabaseSync(':memory:')
  sql.exec(schema)
  zone = new Map()
  failDns = false
  const prepare = (text) => {
    const st = sql.prepare(text)
    let args = []
    const api = {
      bind: (...a) => ((args = a), api),
      run: async () => ({ meta: { changes: Number(st.run(...args).changes) } }),
      first: async () => st.get(...args) ?? null,
      all: async () => ({ results: st.all(...args) }),
    }
    return api
  }
  env = { DB: { prepare }, DNS_TOKEN: 'dns-secret', ZONE_ID: 'z', BASE: 'dashperch.com' }
  let id = 0
  globalThis.fetch = async (url, init) => {
    assert.equal(init.headers.authorization, 'Bearer dns-secret')
    if (failDns) return Response.json({ success: false, errors: [{ message: 'internal detail' }] }, { status: 500 })
    if (init.method === 'POST') {
      zone.set(`r${++id}`, JSON.parse(init.body))
      return Response.json({ success: true, result: { id: `r${id}` } })
    }
    return zone.delete(url.split('/').pop())
      ? Response.json({ success: true, result: {} })
      : Response.json({ success: false }, { status: 404 })
  }
})

const call = (method, path, { body, token, ip = '1.1.1.1' } = {}) =>
  worker.fetch(
    new Request(`https://api.dashperch.com${path}`, {
      method,
      body: body && (typeof body === 'string' ? body : JSON.stringify(body)),
      headers: { 'cf-connecting-ip': ip, ...(token && { authorization: `Bearer ${token}` }) },
    }),
    env,
  )
const signUp = async (ip) => (await call('POST', '/v1/names', { ip })).json()
const value = 'A'.repeat(43)
const published = () => [...zone.values()].map((r) => `${r.type} ${r.name}`)

test('a device publishes and removes only its own records', async () => {
  const a = await signUp()
  const b = await signUp()
  assert.match(a.domain, /^[a-z2-9]{6}\.dashperch\.com$/)
  assert.notEqual(a.domain, b.domain)
  for (const host of ['', 'fullscreen']) {
    assert.equal((await call('PUT', '/v1/challenge', { token: a.token, body: { host, value } })).status, 204)
  }
  assert.deepEqual(published(), [`TXT _acme-challenge.${a.domain}`, `TXT _acme-challenge.fullscreen.${a.domain}`])
  assert.equal((await call('DELETE', '/v1/challenge', { token: b.token, body: { host: '' } })).status, 204)
  assert.equal(zone.size, 2)
  assert.equal((await call('PUT', '/v1/challenge', { token: a.token, body: { host: '', value } })).status, 204)
  assert.equal(zone.size, 2, 'a new value replaces the old one')
  for (const host of ['', 'fullscreen']) await call('DELETE', '/v1/challenge', { token: a.token, body: { host } })
  assert.equal(zone.size, 0)
})

test('bad requests never reach DNS', async () => {
  const { token } = await signUp()
  for (const [t, body, status] of [
    [undefined, { host: '', value }, 401],
    ['0'.repeat(64), { host: '', value }, 401],
    [token, { host: 'www', value }, 400],
    [token, { host: 'toString', value }, 400],
    [token, { host: '../x', value }, 400],
    [token, { host: '', value: 'v=spf1 -all' }, 400],
    [token, { host: '', value: `${value}"` }, 400],
    [token, { value }, 400],
    [token, 'null', 400],
    [token, '{', 400],
    [token, 'x'.repeat(600), 413],
  ]) assert.equal((await call('PUT', '/v1/challenge', { token: t, body })).status, status, JSON.stringify(body))
  assert.equal(zone.size, 0)
})

test('limits hold, also for parallel requests', async () => {
  const same = await Promise.all(Array.from({ length: 8 }, () => call('POST', '/v1/names')))
  assert.equal(same.filter((r) => r.status === 201).length, 3)
  for (let i = 0; i < 60; i++) await call('POST', '/v1/names', { ip: `2.2.2.${i}` })
  assert.equal(sql.prepare('SELECT count(*) n FROM names').get().n, 45)
  sql.exec('UPDATE names SET created = created - 8 * 86400')
  const { token } = await signUp('3.3.3.3')
  let ok = 0
  for (let i = 0; i < 40; i++) ok += (await call('PUT', '/v1/challenge', { token, body: { host: '', value } })).status === 204
  assert.equal(ok, 30)
})

test('one IPv6 network counts as one address', async () => {
  const status = async (ip) => (await call('POST', '/v1/names', { ip })).status
  for (const ip of ['2001:db8:1:2::1', '2001:db8:1:2:ffff::9', '2001:0db8:1:2:3:4:5:6']) assert.equal(await status(ip), 201)
  assert.equal(await status('2001:db8:1:2:abcd::7'), 429)
  assert.equal(await status('2001:db8:1:3::1'), 201)
  assert.equal(await status('2001:db8::1'), 201)
})

test('stores neither tokens nor addresses, and hides internal errors', async () => {
  const { token } = await signUp('9.8.7.6')
  const dump = JSON.stringify(sql.prepare('SELECT * FROM names').all())
  assert.ok(!dump.includes(token) && !dump.includes('9.8.7.6'))
  failDns = true
  const r = await call('PUT', '/v1/challenge', { token, body: { host: '', value } })
  assert.equal(r.status, 502)
  assert.ok(!(await r.text()).includes('internal detail'))
})

test('the hourly job removes records left behind', async () => {
  const { token } = await signUp()
  await call('PUT', '/v1/challenge', { token, body: { host: '', value } })
  await worker.scheduled({}, env)
  assert.equal(zone.size, 1)
  sql.exec('UPDATE records SET created = created - 7200')
  await worker.scheduled({}, env)
  assert.equal(zone.size, 0)
  assert.equal(sql.prepare('SELECT count(*) n FROM records').get().n, 0)
})

// A pretend certificate authority: the order becomes ready once its challenges are accepted.
const csr = (n) => `MI${String(n).padStart(300, 'A')}`
async function fakeCa({ rejectCsr = false } = {}) {
  const pair = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, true, ['sign', 'verify'])
  const ca = { orders: 0, accepted: new Set(), final: false }
  Object.assign(env, {
    ACME_DIRECTORY: 'https://ca/dir', ACME_KID: 'https://ca/acct/1', DNS_SETTLE: 0,
    ACME_KEY: JSON.stringify(await crypto.subtle.exportKey('jwk', pair.privateKey)),
  })
  const cloudflare = globalThis.fetch
  globalThis.fetch = async (url, init) => {
    if (!url.startsWith('https://ca/')) return cloudflare(url, init)
    const headers = { 'replay-nonce': 'n', location: 'https://ca/order/1' }
    const reply = (body, status = 200) => new Response(typeof body === 'string' ? body : JSON.stringify(body), { status, headers })
    if (url === 'https://ca/dir') return reply({ newNonce: 'https://ca/nonce', newOrder: 'https://ca/new' })
    if (url === 'https://ca/nonce') return new Response(null, { headers })
    const jws = JSON.parse(init.body)
    const head = JSON.parse(Buffer.from(jws.protected, 'base64url'))
    assert.equal(head.url, url)
    assert.ok(await crypto.subtle.verify({ name: 'ECDSA', hash: 'SHA-256' }, pair.publicKey,
      Buffer.from(jws.signature, 'base64url'), Buffer.from(`${jws.protected}.${jws.payload}`)))
    const names = ['car.dashperch.com', 'fullscreen.car.dashperch.com']
    if (url === 'https://ca/new') {
      ca.orders++
      assert.deepEqual(JSON.parse(Buffer.from(jws.payload, 'base64url')).identifiers.map((i) => i.value), names)
      return reply({ status: 'pending' }, 201)
    }
    const order = () => ({
      status: ca.final ? 'valid' : ca.accepted.size === 2 ? 'ready' : 'pending',
      authorizations: ['https://ca/authz/0', 'https://ca/authz/1'], finalize: 'https://ca/final', certificate: 'https://ca/cert',
    })
    if (url === 'https://ca/order/1') return reply(order())
    if (url === 'https://ca/final') {
      if (rejectCsr) return reply({ type: 'badCSR', detail: 'internal detail' }, 400)
      ca.final = true
      return reply(order())
    }
    if (url === 'https://ca/cert') return reply('CHAIN')
    const [, kind, i] = url.match(/(authz|chal)\/(\d)$/)
    if (kind === 'chal') {
      assert.equal(zone.size, 2, 'asked the CA to look before the records were there')
      ca.accepted.add(i)
      return reply({})
    }
    return reply({
      status: ca.accepted.has(i) ? 'valid' : 'pending', identifier: { value: names[i] },
      challenges: [{ type: 'http-01' }, { type: 'dns-01', status: 'pending', token: `t${i}`, url: `https://ca/chal/${i}` }],
    })
  }
  return ca
}
const ask = (body, ip) => call('POST', '/v1/certificates', { body, ip })

test('a device gets a certificate for the shared address', async () => {
  const ca = await fakeCa()
  assert.equal((await ask({ csr: csr(1) })).status, 202)
  assert.deepEqual(published(), ['TXT _acme-challenge.car.dashperch.com', 'TXT _acme-challenge.fullscreen.car.dashperch.com'])
  assert.equal((await ask({ csr: csr(1) })).status, 202)
  const done = await ask({ csr: csr(1) })
  assert.deepEqual([done.status, await done.json()], [200, { chain: 'CHAIN' }])
  assert.equal(zone.size, 0)
  assert.equal((await ask({ csr: csr(1) })).status, 200, 'a lost answer can be fetched again')
  assert.equal(ca.orders, 1)
})

test('parallel requests for one certificate create one order', async () => {
  const ca = await fakeCa()
  const got = await Promise.all(Array.from({ length: 5 }, () => ask({ csr: csr(1) })))
  assert.deepEqual(got.map((r) => r.status), [202, 202, 202, 202, 202])
  assert.equal(ca.orders, 1)
  assert.equal(zone.size, 2)
})

test('bad and excess certificate requests never reach the CA', async () => {
  const ca = await fakeCa()
  for (const body of ['{', 'null', {}, { csr: 1 }, { csr: 'MIIB' }, { csr: `${csr(1)}+` }]) assert.equal((await ask(body)).status, 400)
  assert.equal((await ask('x'.repeat(5000))).status, 413)
  assert.equal(ca.orders, 0)
  const got = await Promise.all(Array.from({ length: 14 }, (_, i) => ask({ csr: csr(i) })))
  assert.equal(got.filter((r) => r.status === 429).length, 4)
  assert.equal(ca.orders, 10)
  assert.equal((await ask({ csr: csr(99) }, '5.5.5.5')).status, 202)
  sql.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 1500)
    INSERT INTO certs (id, who, day, created) SELECT i, i, (SELECT max(day) FROM certs), 0 FROM n`)
  assert.equal((await ask({ csr: csr(100) }, '6.6.6.6')).status, 429)
})

test('a refused request stays refused and hides the reason', async () => {
  await fakeCa({ rejectCsr: true })
  for (const status of [202, 202, 502, 409]) {
    const r = await ask({ csr: csr(1) })
    assert.equal(r.status, status)
    assert.ok(!(await r.text()).includes('internal detail'))
  }
  sql.exec('UPDATE txt SET created = created - 7200')
  await worker.scheduled({}, env)
  assert.equal(zone.size, 0)
})
