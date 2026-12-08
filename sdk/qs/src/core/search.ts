// Like URLSearchParams.toString, but it keeps , : @ $ / readable and writes a space as +.
export function renderSearch(params: URLSearchParams): string {
  const parts: string[] = []

  params.forEach((value, key) => {
    parts.push(`${encode(key)}=${encode(value)}`)
  })

  return parts.length ? `?${parts.join('&')}` : ''
}

export function toSearchParams(input: SearchInput): URLSearchParams {
  if (input instanceof URLSearchParams) {
    return input
  }

  if (input instanceof URL) {
    return input.searchParams
  }

  if (typeof input === 'string') {
    return parseString(input)
  }

  if (typeof (input as { url?: unknown }).url === 'string') {
    return parseString((input as { url: string }).url)
  }

  const params = new URLSearchParams()

  for (const [key, value] of Object.entries(input as SearchRecord)) {
    const first = Array.isArray(value) ? value[0] : value

    if (first !== undefined) {
      params.set(key, first)
    }
  }

  return params
}

export type SearchRecord = Record<string, string | string[] | undefined>

export type SearchInput = string | URL | URLSearchParams | { url: string } | SearchRecord

function parseString(input: string): URLSearchParams {
  const start = input.indexOf('?')
  const query = start === -1 ? input : input.slice(start + 1)

  return new URLSearchParams(query.split('#')[0])
}

function encode(text: string): string {
  return encodeURIComponent(text)
    .replace(/%20/g, '+')
    .replace(/%2C/g, ',')
    .replace(/%3A/g, ':')
    .replace(/%40/g, '@')
    .replace(/%24/g, '$')
    .replace(/%2F/g, '/')
}
