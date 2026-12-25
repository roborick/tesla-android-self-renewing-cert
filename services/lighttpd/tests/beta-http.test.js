// node services/lighttpd/tests/beta-http.test.js
const assert = require('node:assert')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const js = path.join(__dirname, '../www-default/beta/js')
const load = (url, isSecureContext) => {
  const window = { location: new URL(url), isSecureContext }
  const ctx = vm.createContext({ window, document: {}, console })
  for (const f of ['core/shared.js', 'display/display-renderer-manager.js']) {
    vm.runInContext(fs.readFileSync(path.join(js, f), 'utf8'), ctx)
  }
  return window.TAHtml
}
const renderer = (ta, id) => new ta.DisplayRendererManager({})._rendererInfoForId(id).id

const plain = load('http://device.teslaandroid.com/beta/', false)
const flavor = plain.createFlavor()
assert.equal(flavor.apiBaseUrl, 'http://device.teslaandroid.com/api')
for (const s of ['audio', 'display', 'gps', 'touchscreen']) {
  assert.equal(flavor[`${s}WebSocket`], `ws://device.teslaandroid.com/sockets/${s}`)
}
assert.deepEqual([0, 1, 2].map((id) => renderer(plain, id)), [0, 2, 2], 'no WebCodecs over http')

const secure = load('https://car.dashperch.com/beta/', true)
assert.equal(secure.createFlavor().apiBaseUrl, 'https://car.dashperch.com/api')
assert.equal(secure.createFlavor().displayWebSocket, 'wss://car.dashperch.com/sockets/display')
assert.deepEqual([0, 1, 2].map((id) => renderer(secure, id)), [0, 1, 2])
console.log('ok')
