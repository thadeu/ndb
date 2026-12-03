/**
 * $regex as in the daemon (internal/query/regex.go): Go RE2 syntax, with the
 * options i, m, s and x, and a pattern of at most 1024 bytes. RE2 has no
 * look-around and no back reference: they are refused here too, so a
 * pattern that works offline also works on the server.
 */

import { invalid } from './errors.js'
import { utf8Length } from './value.js'

const MAX_PATTERN = 1024

const POSIX: Record<string, string> = {
  alnum: '0-9A-Za-z',
  alpha: 'A-Za-z',
  ascii: '\\x00-\\x7F',
  blank: '\\t ',
  cntrl: '\\x00-\\x1F\\x7F',
  digit: '0-9',
  graph: '!-~',
  lower: 'a-z',
  print: ' -~',
  punct: '!-\\/:-@\\[-`{-~',
  space: '\\t\\n\\v\\f\\r ',
  upper: 'A-Z',
  word: '0-9A-Za-z_',
  xdigit: '0-9A-Fa-f',
}

export function compileRegex(pattern: string, options: string): RegExp {
  if (utf8Length(pattern) > MAX_PATTERN) {
    throw invalid(`$regex pattern is longer than ${MAX_PATTERN} bytes`)
  }

  let flags = ''
  let extended = false

  for (const c of options) {
    if (!'imsx'.includes(c)) {
      throw invalid(`unknown $options flag "${c}": supported flags are i, m, s, x`)
    }

    if (c === 'x') {
      extended = true
    } else if (!flags.includes(c)) {
      flags += c
    }
  }

  let source = extended ? stripExtended(pattern) : pattern

  const lead = /^\(\?([imsU]+)\)/.exec(source)

  if (lead) {
    for (const c of lead[1]!) {
      if (c !== 'U' && !flags.includes(c)) {
        flags += c
      }
    }

    source = source.slice(lead[0].length)
  }

  if (/\(\?<?[=!]/.test(source) || /\\[1-9]|\\k</.test(unescapedClasses(source))) {
    throw invalid('$regex: look-around and back references are not supported (RE2 syntax)')
  }

  source = toJS(source)

  try {
    return new RegExp(source, flags + 'u')
  } catch {
    try {
      return new RegExp(source, flags)
    } catch (err) {
      throw invalid(`$regex: ${(err as Error).message}`)
    }
  }
}

/** unescapedClasses drops the text of character classes, where \1 is a byte. */
function unescapedClasses(s: string): string {
  return s.replace(/\[(?:\\.|[^\]\\])*\]/g, '')
}

/** toJS turns the RE2 forms that JavaScript writes another way. */
function toJS(s: string): string {
  return s
    .replace(/\(\?P</g, '(?<')
    .replace(/\[:(\^?)([a-z]+):\]/g, (all, neg: string, name: string) => {
      const set = POSIX[name]

      if (!set) {
        return all
      }

      return neg ? all : set
    })
    .replace(/\\A/g, '^')
    .replace(/\\z/g, '$')
}

/** stripExtended drops the white space and the # comments outside a class. */
function stripExtended(p: string): string {
  let out = ''
  let inClass = false

  for (let i = 0; i < p.length; i++) {
    const c = p[i]!

    if (c === '\\' && i + 1 < p.length) {
      out += c + p[i + 1]
      i++

      continue
    }

    if (inClass) {
      if (c === '[' && p[i + 1] === ':') {
        const end = p.indexOf(':]', i)

        if (end > 0) {
          out += p.slice(i, end + 2)
          i = end + 1

          continue
        }
      }

      if (c === ']') {
        inClass = false
      }

      out += c

      continue
    }

    if (c === '[') {
      inClass = true
      out += c

      if (p[i + 1] === '^') {
        out += '^'
        i++
      }

      if (p[i + 1] === ']') {
        out += ']'
        i++
      }

      continue
    }

    if (c === '#') {
      while (i < p.length && p[i] !== '\n') {
        i++
      }

      continue
    }

    if (' \t\n\r\f\v'.includes(c)) {
      continue
    }

    out += c
  }

  return out
}
