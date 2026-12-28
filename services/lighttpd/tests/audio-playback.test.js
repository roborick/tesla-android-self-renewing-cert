// Run with: node --test services/lighttpd/tests/audio-playback.test.js
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const vm = require('node:vm')
const { test } = require('node:test')

const root = process.env.AUDIO_PLAYER_ROOT || path.join(__dirname, '../www-default')
const players = ['audioplayback.js', 'beta/js/audio/audioplayback.js']

function harness(file) {
  class Events {
    constructor() { this.listeners = {} }
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn) }
    emit(type) { for (const fn of this.listeners[type] || []) fn({}) }
  }
  const seeks = [], rates = [], sources = [], workers = [], timers = new Map(), intervals = new Map()
  let timerId = 0
  class Audio extends Events {
    constructor() { super(); this.time = 0; this.paused = true; this.plays = 0; this.seeking = false }
    get currentTime() { return this.time }
    set currentTime(value) { seeks.push(value); this.time = value }
    set playbackRate(value) { rates.push(value) }
    play() { this.paused = false; this.plays++; return Promise.resolve() }
    pause() { this.paused = true }
    load() { this.time = 0 }
    removeAttribute() {}
  }
  class SourceBuffer extends Events {
    constructor() {
      super(); this.updating = false; this.ranges = []; this.appends = []; this.removes = []
      this.buffered = {
        get length() { return self.ranges.length },
        start: (i) => this.ranges[i][0], end: (i) => this.ranges[i][1],
      }
      const self = this
    }
    appendBuffer(bytes) { assert.equal(this.updating, false); this.appends.push(bytes); this.updating = true }
    complete(ranges = this.ranges) { this.ranges = ranges; this.updating = false; this.emit('updateend') }
    remove(start, end) { this.removes.push([start, end]); this.updating = true }
    abort() { this.updating = false }
  }
  class MediaSource extends Events {
    constructor() { super(); this.readyState = 'closed'; sources.push(this) }
    open() { this.readyState = 'open'; this.emit('sourceopen') }
    addSourceBuffer() { this.sb = new SourceBuffer(); return this.sb }
    removeSourceBuffer() {}
    endOfStream() { this.readyState = 'ended' }
  }
  class Worker {
    constructor(url) { this.url = url; this.messages = []; workers.push(this) }
    postMessage(message) { this.messages.push(message) }
    send(data) { this.onmessage?.({ data }) }
    terminate() { this.terminated = true }
  }
  const audio = new Audio()
  const window = { audioWebsocketUrl: 'wss://example.invalid/audio', dispatchEvent() {} }
  const WorkerURL = class extends URL {
    static createObjectURL() { return 'blob:synthetic' }
    static revokeObjectURL() {}
  }
  vm.runInNewContext(fs.readFileSync(path.join(root, file), 'utf8'), {
    window, navigator: {}, document: { currentScript: { src: `https://example.invalid/${file}` }, createElement: () => audio, body: { appendChild() {} } },
    MediaSource, Worker, Uint8Array, CustomEvent: class {},
    URL: WorkerURL,
    performance: { now: () => 0 },
    setTimeout: (fn) => { timers.set(++timerId, fn); return timerId },
    clearTimeout: (id) => timers.delete(id),
    setInterval: (fn) => { intervals.set(++timerId, fn); return timerId },
    clearInterval: (id) => intervals.delete(id),
  }, { filename: file })
  function start() { window.startAudioPlayback(); sources.at(-1).open(); workers.at(-1).send({ type: 'open' }) }
  function data(size = 16) { workers.at(-1).send({ type: 'data', buf: new ArrayBuffer(size) }) }
  function appendTo(end) { data(); sources.at(-1).sb.complete([[0, end]]) }
  function runTimers() { const pending = [...timers.values()]; timers.clear(); pending.forEach((fn) => fn()) }
  return { window, audio, sources, workers, timers, intervals, seeks, rates, start, data, appendTo, runTimers }
}

for (const file of players) {
  test(`${file}: startup waits for a second of decoded media, not init or packet count`, () => {
    const h = harness(file); h.start()
    assert.equal(h.workers[0].url, new URL('audio-ws-worker.js', `https://example.invalid/${file}`).href)
    assert.equal(h.audio.paused, true, 'startup must not play an empty reservoir')
    h.data(); h.sources[0].sb.complete([]) // initialization has no playable duration
    for (let i = 1; i <= 30; i++) h.appendTo(i * 0.03)
    assert.equal(h.audio.paused, true, 'many small packets are still less than one second')
    h.appendTo(1.01)
    assert.equal(h.audio.paused, false)
    assert.deepEqual(h.seeks, [])
    assert.deepEqual(h.rates, [])
  })

  test(`${file}: real underrun refills; normal steady audio never seeks or changes rate`, () => {
    const h = harness(file); h.start(); h.appendTo(1.1)
    for (let i = 1; i <= 100; i++) { h.audio.time = i; h.appendTo(i + 1.1) }
    h.audio.emit('waiting') // a spurious event with ample reserve must not pause
    assert.equal(h.audio.paused, false)
    assert.deepEqual(h.seeks, [])
    assert.deepEqual(h.rates, [])
    h.audio.time = 101.08; h.audio.emit('waiting')
    assert.equal(h.audio.paused, true, 'underrun must hold playback during refill')
    h.appendTo(101.8); assert.equal(h.audio.paused, true)
    h.appendTo(102.1); assert.equal(h.audio.paused, false)
    assert.deepEqual(h.seeks, [])
    assert.deepEqual(h.rates, [])
  })

  test(`${file}: excess latency alone seeks back to one second; old media is trimmed`, () => {
    const h = harness(file); h.start(); h.appendTo(1.1)
    h.audio.time = 10; h.appendTo(12)
    assert.deepEqual(h.seeks, [], 'two seconds is not yet overflow')
    h.appendTo(12.2)
    assert.deepEqual(h.seeks, [11.2])
    assert.deepEqual(h.rates, [])
    h.sources[0].sb.complete([[9.8, 12.2]])
    assert.ok(h.sources[0].sb.removes.length > 0)
  })

  test(`${file}: socket reconnect resets the reservoir in the same worker`, () => {
    const h = harness(file); h.start(); h.appendTo(1.1)
    const worker = h.workers[0], old = h.sources[0].sb
    worker.send({ type: 'close' })
    for (const tick of h.intervals.values()) tick()
    assert.equal(h.audio.paused, true, 'closed socket must not release the old reservoir')
    worker.send({ type: 'open' })
    assert.equal(h.audio.paused, true)
    assert.equal(h.workers.length, 1)
    assert.equal(h.sources.length, 2)
    h.sources[1].open(); h.data(); h.sources[1].sb.complete([])
    h.appendTo(0.8); assert.equal(h.audio.paused, true)
    old.complete([[0, 5]]) // a retired source may still deliver callbacks
    assert.equal(h.audio.paused, true)
    h.appendTo(1.01); assert.equal(h.audio.paused, false)
  })

  test(`${file}: stop cancels recovery and fences retired source/worker callbacks`, () => {
    const h = harness(file); h.start(); h.appendTo(1.1)
    const oldWorker = h.workers[0], oldSource = h.sources[0], oldBuffer = oldSource.sb
    h.audio.emit('error'); assert.equal(h.timers.size, 1)
    const delayedRecovery = [...h.timers.values()][0]
    h.window.stopAudioPlayback(); h.runTimers(); delayedRecovery()
    oldWorker.send({ type: 'open' }); oldWorker.send({ type: 'data', buf: new ArrayBuffer(16) })
    oldSource.open(); oldBuffer.complete([[0, 3]]); oldBuffer.emit('error')
    assert.equal(h.sources.length, 1, 'stopped playback must not resurrect')
    assert.equal(h.workers.length, 1)
    assert.equal(h.timers.size, 0)
    assert.equal(h.intervals.size, 0)
    assert.equal(h.audio.paused, true)
    h.window.startAudioPlayback(); h.sources[1].open(); h.workers[1].send({ type: 'open' })
    delayedRecovery(); oldWorker.send({ type: 'open' }); oldBuffer.emit('error')
    assert.equal(h.sources.length, 2)
    assert.equal(h.timers.size, 0)
    h.appendTo(0.5); assert.equal(h.audio.paused, true)
    h.appendTo(1.1); assert.equal(h.audio.paused, false)
  })

  test(`${file}: recovery restarts once with a fresh startup hold`, () => {
    const h = harness(file); h.start(); h.appendTo(1.1)
    h.audio.emit('error'); h.audio.emit('error')
    assert.equal(h.timers.size, 1); h.runTimers()
    assert.equal(h.sources.length, 2); assert.equal(h.workers.length, 2)
    h.sources[1].open(); h.workers[1].send({ type: 'open' })
    h.appendTo(0.5); assert.equal(h.audio.paused, true)
    h.appendTo(1.1); assert.equal(h.audio.paused, false)
  })

  test(`${file}: queued media before sourceopen drains and byte backlog stays bounded`, () => {
    const h = harness(file); h.window.startAudioPlayback()
    for (let i = 0; i < 8; i++) h.data(512 * 1024)
    h.sources[0].open()
    const sb = h.sources[0].sb
    for (let i = 0; i < 10; i++) sb.complete([[0, 0.1]])
    assert.ok(sb.appends.length > 0, 'sourceopen must drain already queued packets')
    assert.ok(sb.appends.reduce((n, bytes) => n + bytes.byteLength, 0) <= 2 * 1024 * 1024)
    assert.equal(h.audio.paused, true)
  })
}

test('default and beta player bytes match, including location-relative worker selection', () => {
  assert.equal(fs.readFileSync(path.join(root, players[0]), 'utf8'), fs.readFileSync(path.join(root, players[1]), 'utf8'))
})

test('service-worker resource hashes invalidate both old audio players', () => {
  const crypto = require('node:crypto')
  const manifest = fs.readFileSync(path.join(root, 'flutter_service_worker.js'), 'utf8')
  for (const file of players) {
    const digest = crypto.createHash('md5').update(fs.readFileSync(path.join(root, file))).digest('hex')
    assert.ok(manifest.includes(`"${file}": "${digest}"`), `stale cache hash: ${file}`)
  }
})
