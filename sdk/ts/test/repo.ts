import { join, resolve } from 'node:path'

/** The root of the ndb repo: the tests build the daemon and read spec/ from there. */
export const repoRoot = resolve(import.meta.dirname, '../../..')

/** A path under spec/ (the shared cases of the daemon and every SDK). */
export function specPath(...parts: string[]): string {
  return join(repoRoot, 'spec', ...parts)
}
