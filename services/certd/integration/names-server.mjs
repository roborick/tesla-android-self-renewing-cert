// Runs services/names/worker.js outside Cloudflare, for the integration test.
//   node names-server.mjs <worker.js> <schema.sql> <account key> <account url> <acme directory> <cloudflare api>
import { readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { DatabaseSync } from 'node:sqlite'

const [workerFile, schemaFile, keyFile, kid, directory, cfApi] = process.argv.slice(2)
const { default: worker } = await import(`data:text/javascript,${encodeURIComponent(readFileSync(workerFile, 'utf8'))}`)
const sql = new DatabaseSync(':memory:')
sql.exec(readFileSync(schemaFile, 'utf8'))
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
const env = {
  DB: { prepare }, DNS_TOKEN: 'good-token', ZONE_ID: 'z', BASE: 'dashperch.com', CF_API: cfApi, DNS_SETTLE: 1,
  ACME_DIRECTORY: directory, ACME_KID: kid, ACME_KEY: readFileSync(keyFile, 'utf8'),
}
createServer(async (req, res) => {
  const chunks = []
  for await (const c of req) chunks.push(c)
  const r = await worker.fetch(new Request(`http://names${req.url}`, {
    method: req.method, headers: { 'cf-connecting-ip': '1.1.1.1' }, body: chunks.length ? Buffer.concat(chunks) : undefined,
  }), env)
  console.log(req.method, req.url, r.status)
  res.writeHead(r.status).end(await r.text())
}).listen(8098)
