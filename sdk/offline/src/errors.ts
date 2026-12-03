/**
 * The errors of the local database. The codes are the codes of the daemon
 * (docs/dev/http/errors.md), so an app checks the same code online and
 * offline.
 */

export class NdbError extends Error {
  readonly code: string

  constructor(code: string, message: string) {
    super(`${code}: ${message}`)

    this.name = 'NdbError'
    this.code = code
  }
}

export function invalid(message: string): NdbError {
  return new NdbError('invalid_query', message)
}
