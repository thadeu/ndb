/**
 * Blobs: bytes kept apart from the documents (a photo, a short video, a
 * CSV, a PDF). A document keeps only the reference of the daemon,
 * { $blob: 'sha256:<hex>', size, type }, so the same document is good on
 * the device and on a daemon. The reference is the SHA-256 of the bytes:
 * the same bytes are one blob.
 */

import { NdbError } from './errors.js'
import { sha256 } from './sha256.js'

/** BlobRef is the value of a document field that holds a blob. */
export interface BlobRef {
  $blob: string
  size: number
  type: string
}

/** What putBlob takes: bytes, a Blob or File (its type is the default type), or a string (UTF-8). */
export type BlobData = Uint8Array | ArrayBuffer | ArrayBufferView | Blob | string

const REF = /^(?:sha256:)?([0-9a-f]{64})$/
const OCTETS = 'application/octet-stream'

/** refOf checks a reference (a BlobRef, 'sha256:<hex>' or the bare hex) and gives 'sha256:<hex>'. */
export function refOf(ref: BlobRef | string): string {
  const s = typeof ref === 'string' ? ref : ref?.$blob
  const m = typeof s === 'string' ? REF.exec(s) : null

  if (!m) {
    throw new NdbError('invalid_blob_ref', 'the blob reference is not sha256:<64 hex>')
  }

  return 'sha256:' + m[1]
}

/** toBytes gives a Uint8Array of its own (no view on a bigger buffer), for any store. */
export function toBytes(v: unknown): Uint8Array {
  if (v instanceof ArrayBuffer) {
    return new Uint8Array(v.slice(0))
  }

  if (ArrayBuffer.isView(v)) {
    return new Uint8Array(v.buffer.slice(v.byteOffset, v.byteOffset + v.byteLength))
  }

  throw new NdbError('invalid_request', 'blob data must be bytes, a Blob or a string')
}

/** read turns what putBlob takes into bytes and a type. */
export async function read(data: BlobData, type?: string): Promise<{ bytes: Uint8Array; type: string }> {
  if (typeof data === 'string') {
    return { bytes: new TextEncoder().encode(data), type: type || OCTETS }
  }

  if (typeof Blob !== 'undefined' && data instanceof Blob) {
    return { bytes: new Uint8Array(await data.arrayBuffer()), type: type || data.type || OCTETS }
  }

  return { bytes: toBytes(data), type: type || OCTETS }
}

/** digest is the SHA-256 of bytes in hex: crypto.subtle when the platform has it, else sha256.ts. */
export async function digest(bytes: Uint8Array): Promise<string> {
  const subtle = (globalThis as { crypto?: { subtle?: SubtleCrypto } }).crypto?.subtle

  if (subtle) {
    try {
      const out = new Uint8Array(await subtle.digest('SHA-256', bytes as BufferSource))

      return [...out].map((x) => x.toString(16).padStart(2, '0')).join('')
    } catch {
      // A page on plain http, or an engine with no SHA-256 there: the code below.
    }
  }

  return sha256(bytes)
}
