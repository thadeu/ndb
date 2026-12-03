/**
 * Small encoders with no platform API, so they work in browsers, Node and
 * Hermes (React Native) alike: base64url of UTF-8, a 64-bit FNV-1a hash.
 */

const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'

function utf8(s: string): number[] {
  const out: number[] = []

  for (let i = 0; i < s.length; i++) {
    let c = s.charCodeAt(i)

    if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length) {
      c = 0x10000 + ((c - 0xd800) << 10) + (s.charCodeAt(++i) - 0xdc00)
    }

    if (c < 0x80) {
      out.push(c)
    } else if (c < 0x800) {
      out.push(0xc0 | (c >> 6), 0x80 | (c & 63))
    } else if (c < 0x10000) {
      out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63))
    } else {
      out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 63), 0x80 | ((c >> 6) & 63), 0x80 | (c & 63))
    }
  }

  return out
}

function fromUtf8(bytes: number[]): string {
  let out = ''

  for (let i = 0; i < bytes.length; ) {
    const b = bytes[i]!
    let c: number

    if (b < 0x80) {
      c = b
      i += 1
    } else if (b < 0xe0) {
      c = ((b & 31) << 6) | (bytes[i + 1]! & 63)
      i += 2
    } else if (b < 0xf0) {
      c = ((b & 15) << 12) | ((bytes[i + 1]! & 63) << 6) | (bytes[i + 2]! & 63)
      i += 3
    } else {
      c = ((b & 7) << 18) | ((bytes[i + 1]! & 63) << 12) | ((bytes[i + 2]! & 63) << 6) | (bytes[i + 3]! & 63)
      i += 4
    }

    out += String.fromCodePoint(c)
  }

  return out
}

export function base64url(s: string): string {
  const b = utf8(s)
  let out = ''

  for (let i = 0; i < b.length; i += 3) {
    const n = (b[i]! << 16) | ((b[i + 1] ?? 0) << 8) | (b[i + 2] ?? 0)

    out += ALPHABET[(n >> 18) & 63]! + ALPHABET[(n >> 12) & 63]!

    if (i + 1 < b.length) {
      out += ALPHABET[(n >> 6) & 63]!
    }

    if (i + 2 < b.length) {
      out += ALPHABET[n & 63]!
    }
  }

  return out
}

/** fromBase64url reads base64url with no padding; null when it is not that. */
export function fromBase64url(s: string): string | null {
  if (!/^[A-Za-z0-9_-]*$/.test(s) || s.length % 4 === 1) {
    return null
  }

  const bytes: number[] = []
  let bits = 0
  let acc = 0

  for (const ch of s) {
    acc = (acc << 6) | ALPHABET.indexOf(ch)
    bits += 6

    if (bits >= 8) {
      bits -= 8
      bytes.push((acc >> bits) & 0xff)
    }
  }

  return fromUtf8(bytes)
}

/** hash64 is FNV-1a over the UTF-8 bytes, as 16 hex digits. */
export function hash64(s: string): string {
  let hi = 0xcbf29ce4
  let lo = 0x84222325

  for (const b of utf8(s)) {
    lo ^= b

    const l = lo * 0x1b3
    const h = hi * 0x1b3 + lo * 0x100 + Math.floor(l / 0x100000000)

    lo = l >>> 0
    hi = h >>> 0
  }

  return hi.toString(16).padStart(8, '0') + lo.toString(16).padStart(8, '0')
}
