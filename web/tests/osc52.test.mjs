import assert from 'node:assert/strict'
import test from 'node:test'
import xterm from '@xterm/xterm'
import { parseOsc52, registerClipboardOsc } from '../src/osc52.ts'

const { Terminal } = xterm

test('OSC 52 validates selection, format, UTF-8 and BOM after xterm normalization', () => {
  const text = '\ufeff中文 🙂'
  const data = Buffer.from(text).toString('base64')
  for (const target of ['', 'c', 'cp', '0c7']) assert.equal(parseOsc52(`${target};${data}`), text)
  assert.equal(parseOsc52('c;Z\tg\r\n== '), 'f')
  assert.equal(parseOsc52('c;Zg'), 'f')
  assert.equal(parseOsc52('c;Zm8'), 'fo')
  for (const input of ['c', 'p;Zg==', '0;Zg==', 'foo_c;Zg==', 'c; ?', 'c;', 'c; \n',
    'c;Zg=', 'c;AA=', 'c;Z=g=', 'c;Zg;=', 'c;Z', 'c;Zg===', 'c;_w==', 'c;/w==']) {
    assert.equal(parseOsc52(input), undefined, JSON.stringify(input))
  }
})

test('OSC 52 checks decoded bytes before decoding, including equal-length boundary samples', () => {
  for (const [size, length, padding, allowed] of [
    [524_288, 699_052, '=', true], [524_289, 699_052, '', false], [524_290, 699_056, '==', false],
  ]) {
    const text = 'a'.repeat(size)
    const data = Buffer.from(text).toString('base64')
    assert.equal(data.length, length)
    assert.equal(data.match(/=*$/)[0], padding)
    for (const encoded of [data, data.replace(/=+$/, '')]) {
      const result = parseOsc52(`c;${encoded}`)
      assert.equal(result?.length, allowed ? size : undefined)
      if (allowed) assert.ok(result === text)
    }
  }
})

test('xterm uses the epoch of the whole OSC, with a shared ESC ending one and starting the next', async t => {
  const terminal = new Terminal({ allowProposedApi: true })
  t.after(() => terminal.dispose())
  let epoch = 0
  const got = []
  registerClipboardOsc(terminal, () => epoch, (data, source) => got.push([parseOsc52(data), source]))
  const write = data => new Promise(resolve => terminal.write(Buffer.from(data), resolve))
  const barrier = value => new Promise(resolve => terminal.write('', () => { epoch = value; resolve() }))

  await write('\x1b]')
  await barrier(1)
  await write('52;c;SGVsbG8=\x1b]52;c;T0s=\x07')
  await write('\x1b]52;c;Z')
  await write('\ng==\x1b')
  await write('\\')
  await write('\x1b]52;c;QQ==')
  await barrier(2)
  await write('\x07\x1b]52;c;Yg==\x07')
  await barrier(0)
  await write('\x1b')
  await barrier(3)
  await write(']52;c;QQ==\x07\x1b[31mnormal\x1b[0m')
  await barrier(0)
  await write(Uint8Array.of(0xc2))
  await barrier(4)
  await write(Buffer.concat([Buffer.of(0x9d), Buffer.from('52;c;QQ==\x07\u009d52;c;Yw==\u009c')]))
  await write('\x1b]52;c;QQ==\x18')
  await write('\x1b]52;c;ZA==\x07')

  assert.deepEqual(got, [['OK', 1], ['f', 1], ['b', 2], ['c', 4], ['d', 4]])
  assert.equal(terminal.buffer.active.getLine(0).translateToString(true), 'normal')
})
