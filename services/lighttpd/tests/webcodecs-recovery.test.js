// node services/lighttpd/tests/webcodecs-recovery.test.js
const assert = require('node:assert')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')

const file = process.argv[2] || path.join(__dirname, '../www-default/h264WebCodecsWorker.js')
const messages = []
const decoders = []
class VideoDecoder {
  constructor(cb) { this.cb = cb; this.state = 'unconfigured'; this.decoded = 0; decoders.push(this) }
  configure() { if (this.state === 'closed') throw new Error('InvalidStateError'); this.state = 'configured' }
  decode() { this.decoded++ }
  fail() { this.state = 'closed'; this.cb.error(new Error('decode failed')) }
}
const gl = new Proxy({}, { get: () => () => 1 })
const self = { postMessage: (m) => messages.push(m) }
const ctx = vm.createContext({ self, postMessage: self.postMessage, VideoDecoder, EncodedVideoChunk: class {}, Uint8Array, console })
vm.runInContext(fs.readFileSync(file, 'utf8'), ctx)

const send = (...bytes) => self.onmessage({ data: { h264Data: Uint8Array.from(bytes) } })
const keyframe = () => send(0, 0, 0, 1, 0x67, 0x42, 0, 0x1f, 0, 0, 0, 1, 0x68, 1, 0, 0, 0, 1, 0x65, 1)
self.onmessage({ data: { canvas: { getContext: () => gl }, displayWidth: 1280, displayHeight: 720 } })

keyframe()
assert.equal(decoders[0].decoded, 1)
decoders[0].fail()
assert.ok(messages.some((m) => m.error && m.closed), 'page is told the decoder closed')
keyframe()
assert.equal(decoders.length, 2, 'a new decoder replaces the closed one')
assert.equal(decoders[1].decoded, 1, 'video resumes at the next keyframe')

vm.runInContext(`
  var closed = 0
  for (let i = 0; i < 60; i++) pendingFrames.push({ id: i, close() { closed++ } })
`, ctx)
send(0, 0, 0, 1, 0x41, 1)
assert.equal(vm.runInContext('pendingFrames.length', ctx), 1, 'a backlog keeps one frame to show')
assert.equal(vm.runInContext('pendingFrames[0].id', ctx), 59, 'and it is the newest')
console.log('ok')
