// node --test services/lighttpd/tests/root-promotion.test.js
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const crypto = require('node:crypto')
const { execFileSync, spawnSync } = require('node:child_process')
const { test } = require('node:test')
const www = path.join(__dirname, '../www-default')
const repo = path.resolve(www, '../../..')
const read = (f) => fs.readFileSync(path.join(www, f), 'utf8')
const root = read('index.html')
const beta = read('beta/index.html')
const release = '?release=root-20261227'
const helper = /  <!-- Root cache update: start -->[\s\S]*?  <!-- Root cache update: end -->\n/
const urls = (html) => [...html.matchAll(/(?:src|href)="([^"]+)"/g)].map((m) => m[1])

test('root reuses accepted beta markup, with only base and cache update helper added', () => {
  assert.equal(root.replace('  <base href="/beta/" />\n', '').replace(helper, ''), beta)
  assert.ok(root.includes('<base href="/beta/" />'))
  // SHA-256 of accepted ea4e2d6 beta entry; keep this runnable in shallow CI checkouts.
  assert.equal(crypto.createHash('sha256').update(beta.replaceAll(release, '')).digest('hex'), '42f405b430f103cbf90c658d3b77c08d6ae900c4cb93872cb435c65525520a3e')
  assert.ok(!/location\.(?:href|replace|assign)/.test(root))
})

test('root and beta entry resources resolve to existing shared files and bypass old SW keys', () => {
  for (const [html, page] of [[root, '/'], [beta, '/beta/']]) {
    const base = new URL(html.match(/<base href="([^"]+)"/)?.[1] || page, 'https://pi.invalid' + page)
    for (const value of urls(html).filter((u) => u !== '/beta/')) {
      const url = new URL(value, base)
      assert.ok(fs.statSync(path.join(www, url.pathname)).isFile(), url.href)
      if (/\.(js|css)$/.test(url.pathname)) assert.equal(url.search, release)
    }
  }
})

test('root uses origin API/socket flavor and base-relative renderer paths on HTTP and HTTPS', () => {
  for (const protocol of ['http:', 'https:']) {
    const window = { location: new URL(protocol + '//pi.invalid/'), isSecureContext: protocol === 'https:' }
    const ctx = vm.createContext({ window, document: {}, console })
    for (const file of ['core/shared.js', 'display/display-renderer-manager.js']) {
      vm.runInContext(read('beta/js/' + file), ctx)
    }
    const flavor = window.TAHtml.createFlavor()
    assert.equal(flavor.apiBaseUrl, protocol + '//pi.invalid/api')
    for (const name of ['audio', 'display', 'gps', 'touchscreen']) {
      assert.equal(flavor[name + 'WebSocket'], (protocol === 'https:' ? 'wss:' : 'ws:') + '//pi.invalid/sockets/' + name)
    }
    const manager = new window.TAHtml.DisplayRendererManager({})
    for (const id of [0, 1, 2]) {
      const info = manager._rendererInfoForId(id)
      assert.equal(info.id, id === 1 && protocol === 'http:' ? 2 : id)
      const url = new URL(info.scriptPath, protocol + '//pi.invalid/beta/')
      assert.ok(fs.existsSync(path.join(www, url.pathname)))
    }
  }
  const playerUrl = new URL(urls(root).find((u) => u.includes('audioplayback.js')), 'https://pi.invalid/beta/')
  assert.equal(new URL('audio-ws-worker.js', playerUrl).pathname, '/beta/js/audio/audio-ws-worker.js')
  assert.equal(read('audioplayback.js'), read('beta/js/audio/audioplayback.js'))
})

test('page version matches the Tesla Android build version', () => {
  const build = fs.readFileSync(path.join(repo, 'vendor.mk'), 'utf8').match(/ro\.tesla-android\.build\.version=(\S+)/)[1]
  const window = {}
  vm.runInContext(read('beta/js/core/shared.js'), vm.createContext({ window, console }))
  assert.equal(window.TAHtml.constants.APP_VERSION, build)
})

test('SW hashes match root, beta entry and all entry script/style assets', () => {
  const source = read('flutter_service_worker.js')
  const resources = JSON.parse(source.match(/const RESOURCES = (\{[\s\S]*?\});/)[1])
  const files = new Set(['index.html', '/', 'beta/index.html', ...urls(beta).filter((u) => /\.(js|css)\?/.test(u)).map((u) => 'beta/' + u.replace(/^\.\//, '').split('?')[0])])
  for (const file of files) {
    const bytes = fs.readFileSync(path.join(www, file === '/' ? 'index.html' : file))
    assert.equal(resources[file], crypto.createHash('md5').update(bytes).digest('hex'), file)
  }
})

test('Flutter fetch handler leaves release-qualified entry assets to the network, with root online-first', async () => {
  const handlers = {}
  let opens = 0
  const network = { clone() { return this } }
  const context = {
    self: { location: { origin: 'https://pi.invalid' }, addEventListener(name, handler) { handlers[name] = handler } },
    caches: { open: async () => { opens++; return { match: async () => 'old cache', put() {} } } },
    fetch: async () => network,
  }
  vm.runInNewContext(read('flutter_service_worker.js'), context)
  for (const value of urls(root).filter((u) => /\.(js|css)\?/.test(u))) {
    let intercepted = false
    handlers.fetch({ request: { method: 'GET', url: new URL(value, 'https://pi.invalid/beta/').href }, respondWith() { intercepted = true } })
    assert.equal(intercepted, false, value)
  }
  assert.equal(opens, 0)
  let response
  handlers.fetch({ request: { method: 'GET', url: 'https://pi.invalid/' }, respondWith(promise) { response = promise } })
  assert.equal(await response, network)
  // The old normalization explains why ?v= would not be a safe release token.
  handlers.fetch({ request: { method: 'GET', url: 'https://pi.invalid/beta/js/core/shared.js?v=old' }, respondWith(promise) { response = promise } })
  assert.equal(await response, 'old cache')
})

test('root updates only an existing same-origin root Flutter worker, with no registration or unregister', async () => {
  const code = root.match(helper)?.[0].match(/<script>([\s\S]*?)<\/script>/)?.[1]
  assert.ok(code, 'root cache helper present')
  const updates = []
  const registration = (scope, scriptURL, slot = 'active') => ({ scope, [slot]: { scriptURL }, update() { updates.push(scriptURL); return Promise.resolve() } })
  const registrations = [
    registration('https://pi.invalid/', 'https://pi.invalid/flutter_service_worker.js?v=old'),
    registration('https://pi.invalid/', 'https://pi.invalid/other-worker.js'),
    registration('https://pi.invalid/beta/', 'https://pi.invalid/flutter_service_worker.js'),
    registration('https://else.invalid/', 'https://else.invalid/flutter_service_worker.js'),
    registration('https://pi.invalid/', 'https://pi.invalid/flutter_service_worker.js', 'waiting'),
  ]
  const context = { URL, location: new URL('https://pi.invalid/'), navigator: { serviceWorker: { getRegistrations: async () => registrations } } }
  await vm.runInNewContext(code, context)
  assert.deepEqual(updates, ['https://pi.invalid/flutter_service_worker.js?v=old', 'https://pi.invalid/flutter_service_worker.js'])
  await vm.runInNewContext(code, { URL, location: context.location, navigator: {} })
  await vm.runInNewContext(code, { ...context, navigator: { serviceWorker: { getRegistrations: async () => { throw Error('disabled') } } } })
})

test('installer root, beta and SW entries use exact upstream stock and distinct backup names', () => {
  const installer = fs.readFileSync(path.join(repo, 'tools/certd-install.sh'), 'utf8')
  const prefix = installer.split('case "${1:-}" in')[0]
  const result = execFileSync('bash', ['-c', prefix + '\nprintf "%s\\n" "${files[@]}"; for f in "${files[@]}"; do IFS=: read -r d src sum <<< "$f"; saved "$d"; done', path.join(repo, 'tools/certd-install.sh')], { encoding: 'utf8' }).trim().split('\n')
  const entries = result.slice(0, result.length / 2)
  const backups = result.slice(result.length / 2)
  assert.equal(entries.length, backups.length)
  assert.equal(new Set(backups).size, backups.length)
  for (const file of ['index.html', 'beta/index.html', 'flutter_service_worker.js']) {
    const src = 'services/lighttpd/www-default/' + file
    const entry = entries.find((e) => e.split(':')[1] === src)
    assert.ok(entry, file + ' installed and restored through files array')
    // Obtained from git show 6e139bf:<src> | shasum -a 256, not from installed files.
    const stock = {
      'index.html': 'd00c470d41d486448157a20dd86544bf14cd9240bf6670cf3dcd82e71a61836f',
      'beta/index.html': '42f405b430f103cbf90c658d3b77c08d6ae900c4cb93872cb435c65525520a3e',
      'flutter_service_worker.js': 'b4a6c644fda903731748e7e02b113a57e0d320afb5ce770920d8ef325e6e27b5',
    }
    assert.equal(entry.split(':')[2], stock[file])
  }
  // Exercise the actual shared guard on a backed-up older install and an unknown file.
  for (const savedStock of [true, false]) {
    const script = prefix + `\nconnect() { :; }; sh_() { :; }; files=("/vendor/index.html:README.md:stock"); dev_hash() { if [[ "$1" == *certd-backup* ]]; then echo ${savedStock ? 'stock' : 'unknown'}; else echo older; fi; }; check`
    const run = spawnSync('bash', ['-c', script, path.join(repo, 'tools/certd-install.sh')], { encoding: 'utf8' })
    assert.equal(run.status, savedStock ? 0 : 1, run.stderr)
  }
  assert.match(installer, /keep "\$d" "\$b"/)
  assert.match(installer, /cp \$b \$d && chmod 644 \$d/)
  // Exercise real keep()/saved() and uninstall's restore command on local fixtures only.
  const scratch = fs.mkdtempSync(path.join(process.env.TMPDIR || require('node:os').tmpdir(), 'root-promotion-'))
  try {
    const restore = installer.match(/sh_ "(cp \$b \$d && chmod 644 \$d)"/)[1]
    for (const file of ['index.html', 'beta/index.html', 'flutter_service_worker.js']) {
      const target = path.join(scratch, 'www', file)
      fs.mkdirSync(path.dirname(target), { recursive: true })
      fs.writeFileSync(target, 'fixture stock: ' + file)
      const run = prefix + '\nbackup="$1/backup"; mkdir -p "$backup"; sh_() { bash -c "$1"; }; d="$2"; b=$(saved "$d"); keep "$d" "$b"; printf patched > "$d"; keep "$d" "$b"; sh_ "' + restore + '"'
      execFileSync('bash', ['-c', run, path.join(repo, 'tools/certd-install.sh'), scratch, target])
      assert.equal(fs.readFileSync(target, 'utf8'), 'fixture stock: ' + file)
      assert.equal(fs.statSync(target).mode & 0o777, 0o644)
    }
    assert.deepEqual(fs.readdirSync(path.join(scratch, 'backup')).sort(), ['beta_index.html', 'flutter_service_worker.js', 'index.html'])
  } finally {
    fs.rmSync(scratch, { recursive: true, force: true })
  }
})
