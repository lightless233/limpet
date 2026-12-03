import type { Terminal } from '@xterm/xterm'

export function parseOsc52(data: string): string | undefined {
  const separator = data.indexOf(';')
  if (separator < 0) return
  const selection = data.slice(0, separator)
  if (selection !== '' && (!/^[cps0-7]+$/.test(selection) || !selection.includes('c'))) return

  const encoded = data.slice(separator + 1).replace(/[ \t\r\n]/g, '')
  if (!/^[A-Za-z0-9+/]+={0,2}$/.test(encoded)) return
  const padding = encoded.endsWith('==') ? 2 : encoded.endsWith('=') ? 1 : 0
  const remainder = encoded.length % 4
  if (remainder === 1 || (padding && remainder)) return
  const bytes = Math.floor(encoded.length * 3 / 4) - padding
  if (bytes === 0 || bytes > 524_288) return

  try {
    const binary = atob(encoded.padEnd(encoded.length + ((4 - remainder) % 4), '='))
    return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(
      Uint8Array.from(binary, char => char.charCodeAt(0)),
    ) || undefined
  } catch {
    return undefined
  }
}

interface ClipboardCandidate {
  owner: symbol
  run: () => void
}

let pending: ClipboardCandidate | undefined
let writing = false
let entryId = 0

export function nextClipboardEntryId() { return ++entryId }

export function cancelClipboardCandidate(owner: symbol) {
  if (pending?.owner === owner) pending = undefined
}

export function queueClipboardCandidate(owner: symbol, run: () => void) {
  if (writing) pending = { owner, run }
  else run()
}

export function clipboardBusy() { return writing }

export function writeClipboard(text: string, settled: (copied: boolean) => void) {
  writing = true
  const finish = (copied: boolean) => {
    writing = false
    const next = pending
    pending = undefined
    try { settled(copied) } finally { next?.run() }
  }
  try {
    void navigator.clipboard.writeText(text).then(() => finish(true), () => finish(false))
  } catch {
    finish(false)
  }
}

// xterm 6.0.0 exposes only the final OSC payload publicly. Observe its existing
// decoder and transition table so OSC provenance uses exactly the same boundaries.
interface XtermClipboardInput {
  _utf8Decoder: { interim: Uint8Array; decode(bytes: Uint8Array, target: Uint32Array): number }
  _parser: {
    currentState: number
    _transitions: { table: Uint8Array }
    _oscParser: { end(success: boolean, promiseResult?: boolean): void | Promise<boolean> }
    parse(data: Uint32Array, length: number, promiseResult?: boolean): void | Promise<boolean>
  }
}

const ESC = 0x1b
const ESCAPE = 1
const OSC_START = 4
const OSC_END = 6
const DCS_UNHOOK = 14

export function registerClipboardOsc(terminal: Terminal, epoch: () => number, receive: (data: string, epoch: number) => void) {
  const { _parser: parser, _utf8Decoder: decoder } = (terminal as Terminal & {
    _core: { _inputHandler: XtermClipboardInput }
  })._core._inputHandler
  let utf8Epoch = 0
  let firstEpoch: number | undefined
  const decode = decoder.decode.bind(decoder)
  decoder.decode = (bytes, target) => {
    const mark = epoch()
    firstEpoch = decoder.interim[0] === 0xc2 && (bytes[0]! & 0xc0) === 0x80 ? utf8Epoch : undefined
    const length = decode(bytes, target)
    if (bytes.length) utf8Epoch = mark
    return length
  }

  let escapeEpoch = 0
  let oscEpoch = 0
  let endings: number[] = []
  let ending = 0
  let callbackEpoch = 0
  let paused = false
  const parse = parser.parse.bind(parser)
  parser.parse = (data, length, promiseResult) => {
    if (!paused) {
      endings = []
      ending = 0
      const mark = epoch()
      if (mark === 0) {
        escapeEpoch = oscEpoch = 0
      } else {
        if (escapeEpoch !== mark) escapeEpoch = 0
        if (oscEpoch !== mark) oscEpoch = 0
        const table = parser._transitions.table
        let state = parser.currentState
        for (let i = 0; i < length; i++) {
          const code = data[i]!
          const codeEpoch = i === 0 ? firstEpoch ?? mark : mark
          const transition = table[(state << 8) | Math.min(code, 0xa0)]!
          const action = transition >> 4
          if (action === OSC_START) oscEpoch = code === 0x5d ? escapeEpoch : codeEpoch
          if (action === OSC_END) endings.push(oscEpoch === codeEpoch ? oscEpoch : 0)
          state = transition & 15
          if (code === ESC) {
            if (action === OSC_END || action === DCS_UNHOOK) state = ESCAPE
            escapeEpoch = state === ESCAPE ? codeEpoch : 0
          }
        }
      }
      firstEpoch = undefined
    }
    const result = parse(data, length, promiseResult)
    paused = Boolean(result)
    return result
  }

  const end = parser._oscParser.end.bind(parser._oscParser)
  parser._oscParser.end = (success, promiseResult) => {
    if (!paused || promiseResult === undefined) callbackEpoch = endings[ending++] ?? 0
    return end(success, promiseResult)
  }
  terminal.parser.registerOscHandler(52, data => {
    if (callbackEpoch) receive(data, callbackEpoch)
    return true
  })
}
