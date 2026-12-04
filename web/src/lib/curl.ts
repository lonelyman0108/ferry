export interface ParsedHeader {
  key: string
  value: string
}

export type ParseRequestResult =
  | {
      ok: true
      method: string
      url: string
      headers: ParsedHeader[]
      body: string
    }
  | {
      ok: false
      error: string
    }

const SUPPORTED_METHODS = new Set(['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS'])

// 常见带参数值的短选项，避免把它们的参数误判为位置 URL。
const SHORT_VALUE_OPTS = new Set([
  'X',
  'H',
  'b',
  'A',
  'd',
  'e',
  'F',
  'u',
  'x',
  'o',
  'm',
  'T',
  'w',
  'c',
  'D',
  'E',
  'K',
  'r',
  'Y',
  'y',
  'z',
  'Q',
  't',
])

// 常见带参数值的长选项。
const LONG_VALUE_OPTS = new Set([
  '--request',
  '--header',
  '--cookie',
  '--user-agent',
  '--referer',
  '--data',
  '--data-raw',
  '--data-binary',
  '--data-ascii',
  '--data-urlencode',
  '--json',
  '--form',
  '--form-string',
  '--url',
  '--user',
  '--proxy',
  '--proxy-user',
  '--output',
  '--max-time',
  '--connect-timeout',
  '--resolve',
  '--cacert',
  '--cert',
  '--key',
  '--cookie-jar',
  '--dump-header',
  '--interface',
  '--limit-rate',
  '--max-redirs',
  '--retry',
  '--retry-delay',
  '--write-out',
  '--oauth2-bearer',
  '--unix-socket',
  '--capath',
])

export function formatHeaders(headers: ParsedHeader[]): string {
  return headers.map((h) => `${h.key}: ${h.value}`).join('\n')
}

export function parseRequestText(raw: string): ParseRequestResult {
  try {
    const normalized = raw.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
    const trimmed = normalized.trim()
    if (!trimmed) {
      return { ok: false, error: '请输入 cURL 命令或原始 HTTP 请求' }
    }

    const withoutPrompt = trimmed.replace(/^(?:\$|#|>)\s+(?=curl(?:\.exe)?(?:\s|\\|$))/i, '')
    if (/^curl(?:\.exe)?(?:\s|\\|$)/i.test(withoutPrompt)) {
      return parseCurlCommand(withoutPrompt)
    }

    const rawResult = parseRawHttp(normalized)
    if (rawResult) return rawResult

    return { ok: false, error: '无法识别为 cURL 命令或原始 HTTP 请求' }
  } catch {
    return { ok: false, error: '解析请求失败，请检查格式' }
  }
}

function isPlainHttpHost(hostWithPort: string): boolean {
  let host = hostWithPort.trim().toLowerCase()
  if (!host) return false
  if (host.startsWith('[')) {
    // IPv6 字面量，如 [::1] 或 [::1]:8080
    return true
  }
  const colonCount = (host.match(/:/g) ?? []).length
  if (colonCount > 1) {
    // 无方括号的裸 IPv6 地址
    return true
  }
  if (colonCount === 1) {
    host = host.slice(0, host.indexOf(':'))
  }
  if (host === 'localhost' || host.endsWith('.localhost')) return true
  if (/^\d{1,3}(?:\.\d{1,3}){3}$/.test(host)) {
    const parts = host.split('.').map(Number)
    if (parts.every((n) => n >= 0 && n <= 255)) return true
  }
  return false
}

function normalizeUrl(raw: string): string | null {
  const value = raw.trim()
  if (!value) return null
  let candidate = value
  if (!/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(candidate)) {
    const slashIdx = candidate.search(/[/?#]/)
    const hostPart = slashIdx >= 0 ? candidate.slice(0, slashIdx) : candidate
    if (!hostPart || hostPart.includes(' ')) return null
    const scheme = isPlainHttpHost(hostPart) ? 'http' : 'https'
    candidate = `${scheme}://${candidate}`
  }
  try {
    const parsed = new URL(candidate)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null
    if (!parsed.hostname) return null
    return parsed.toString()
  } catch {
    return null
  }
}

function addHeader(headers: ParsedHeader[], key: string, value: string) {
  const cleanKey = key.trim()
  if (!cleanKey || cleanKey.startsWith(':')) return
  const cleanValue = value.trim()
  if (cleanKey.toLowerCase() === 'cookie') {
    if (!cleanValue) return
    const existing = headers.find((h) => h.key.toLowerCase() === 'cookie')
    if (existing) {
      existing.value = existing.value ? `${existing.value}; ${cleanValue}` : cleanValue
      return
    }
  }
  headers.push({ key: cleanKey, value: cleanValue })
}

function parseHeaderLine(headers: ParsedHeader[], line: string) {
  const idx = line.indexOf(':')
  if (idx <= 0) return
  addHeader(headers, line.slice(0, idx), line.slice(idx + 1))
}

function decodeAnsiCEscape(input: string, start: number): { text: string; next: number } {
  const ch = input[start]
  switch (ch) {
    case 'n':
      return { text: '\n', next: start + 1 }
    case 'r':
      return { text: '\r', next: start + 1 }
    case 't':
      return { text: '\t', next: start + 1 }
    case 'a':
      return { text: '\x07', next: start + 1 }
    case 'b':
      return { text: '\b', next: start + 1 }
    case 'e':
    case 'E':
      return { text: '\x1b', next: start + 1 }
    case 'f':
      return { text: '\f', next: start + 1 }
    case 'v':
      return { text: '\v', next: start + 1 }
    case '\\':
      return { text: '\\', next: start + 1 }
    case "'":
      return { text: "'", next: start + 1 }
    case '"':
      return { text: '"', next: start + 1 }
    case 'x': {
      const hex = input.slice(start + 1, start + 3).match(/^[0-9a-fA-F]{1,2}/)?.[0]
      if (hex) {
        return { text: String.fromCharCode(parseInt(hex, 16)), next: start + 1 + hex.length }
      }
      return { text: '\\x', next: start + 1 }
    }
    case 'u': {
      const hex = input.slice(start + 1, start + 5).match(/^[0-9a-fA-F]{1,4}/)?.[0]
      if (hex) {
        return { text: String.fromCodePoint(parseInt(hex, 16)), next: start + 1 + hex.length }
      }
      return { text: '\\u', next: start + 1 }
    }
    case 'U': {
      const hex = input.slice(start + 1, start + 9).match(/^[0-9a-fA-F]{1,8}/)?.[0]
      if (hex) {
        const cp = parseInt(hex, 16)
        if (cp <= 0x10ffff) {
          return { text: String.fromCodePoint(cp), next: start + 1 + hex.length }
        }
      }
      return { text: '\\U', next: start + 1 }
    }
    default: {
      const oct = input.slice(start, start + 3).match(/^[0-7]{1,3}/)?.[0]
      if (oct) {
        return { text: String.fromCharCode(parseInt(oct, 8) & 0xff), next: start + oct.length }
      }
      return { text: ch ?? '', next: start + 1 }
    }
  }
}

type TokenizeResult = { ok: true; tokens: string[] } | { ok: false; error: string }

function tokenizeShell(input: string): TokenizeResult {
  const tokens: string[] = []
  let current = ''
  let hasToken = false
  let i = 0
  const n = input.length

  while (i < n) {
    const ch = input[i]

    // 行尾反斜杠或 Windows 命令行 ^ 续行。
    if ((ch === '\\' || ch === '^') && input[i + 1] === '\n') {
      i += 2
      continue
    }

    if (/\s/.test(ch)) {
      if (hasToken) {
        tokens.push(current)
        current = ''
        hasToken = false
      }
      i++
      continue
    }

    // ANSI-C 引号 $'...'
    if (ch === '$' && input[i + 1] === "'") {
      hasToken = true
      i += 2
      let closed = false
      while (i < n) {
        if (input[i] === "'") {
          i++
          closed = true
          break
        }
        if (input[i] === '\\' && i + 1 < n) {
          const decoded = decodeAnsiCEscape(input, i + 1)
          current += decoded.text
          i = decoded.next
        } else {
          current += input[i]
          i++
        }
      }
      if (!closed) {
        return { ok: false, error: 'cURL 命令中存在未闭合的引号' }
      }
      continue
    }

    // 单引号 '...'
    if (ch === "'") {
      hasToken = true
      i++
      let closed = false
      while (i < n) {
        if (input[i] === "'") {
          i++
          closed = true
          break
        }
        current += input[i]
        i++
      }
      if (!closed) {
        return { ok: false, error: 'cURL 命令中存在未闭合的单引号' }
      }
      continue
    }

    // 双引号 "..."
    if (ch === '"') {
      hasToken = true
      i++
      let closed = false
      while (i < n) {
        if (input[i] === '"') {
          i++
          closed = true
          break
        }
        if (input[i] === '\\' && i + 1 < n) {
          const next = input[i + 1]
          if (next === '\n') {
            i += 2
          } else if (next === '"' || next === '\\' || next === '$' || next === '`') {
            current += next
            i += 2
          } else {
            current += '\\' + next
            i += 2
          }
        } else {
          current += input[i]
          i++
        }
      }
      if (!closed) {
        return { ok: false, error: 'cURL 命令中存在未闭合的双引号' }
      }
      continue
    }

    // 未加引号的反斜杠转义
    if (ch === '\\' && i + 1 < n) {
      hasToken = true
      current += input[i + 1]
      i += 2
      continue
    }

    // Windows 命令行 Copy as cURL (cmd) 的 ^"..."^" 引号块
    if (ch === '^' && input[i + 1] === '"') {
      hasToken = true
      i += 2
      let closed = false
      while (i < n) {
        if (input[i] === '^' && input[i + 1] === '"') {
          i += 2
          closed = true
          break
        }
        if (
          input[i] === '^' &&
          input[i + 1] === '\\' &&
          input[i + 2] === '^' &&
          input[i + 3] === '"'
        ) {
          current += '"'
          i += 4
          continue
        }
        if (input[i] === '\\' && input[i + 1] === '"') {
          current += '"'
          i += 2
          continue
        }
        if (input[i] === '^' && i + 1 < n) {
          if (input[i + 1] === '\n') {
            i += 2
          } else {
            current += input[i + 1]
            i += 2
          }
          continue
        }
        current += input[i]
        i++
      }
      if (!closed) {
        return { ok: false, error: 'cURL 命令中存在未闭合的双引号' }
      }
      continue
    }

    // Windows 命令行 ^ 转义（用于复制为 cmd 格式）
    if (ch === '^' && i + 1 < n && /[&|<>^%!]/.test(input[i + 1])) {
      hasToken = true
      current += input[i + 1]
      i += 2
      continue
    }

    hasToken = true
    current += ch
    i++
  }

  if (hasToken) {
    tokens.push(current)
  }

  return { ok: true, tokens }
}

function encodeDataUrlencode(raw: string): string {
  const eqIdx = raw.indexOf('=')
  if (eqIdx === -1) return encodeURIComponent(raw)
  const name = raw.slice(0, eqIdx)
  const content = raw.slice(eqIdx + 1)
  if (!name) return encodeURIComponent(content)
  return `${name}=${encodeURIComponent(content)}`
}

function appendQueryData(url: string, queryData: string): string {
  if (!queryData) return url
  const hashIdx = url.indexOf('#')
  const base = hashIdx >= 0 ? url.slice(0, hashIdx) : url
  const hash = hashIdx >= 0 ? url.slice(hashIdx) : ''
  const sep = base.includes('?') ? '&' : '?'
  return `${base}${sep}${queryData}${hash}`
}

function parseCurlCommand(input: string): ParseRequestResult {
  const tokRes = tokenizeShell(input)
  if (!tokRes.ok) return tokRes
  const tokens = tokRes.tokens
  if (!tokens.length || !/^curl(?:\.exe)?$/i.test(tokens[0])) {
    return { ok: false, error: '无法识别为 cURL 命令' }
  }

  let explicitMethod = ''
  let forceGet = false
  let headFlag = false
  let hasDataFlag = false
  let jsonFlag = false
  let rawUrl = ''
  const headers: ParsedHeader[] = []
  const dataParts: string[] = []
  let endOfOpts = false

  const applyOption = (opt: string, value: string): string | null => {
    switch (opt) {
      case '-X':
      case '--request': {
        const m = value.trim().toUpperCase()
        if (!SUPPORTED_METHODS.has(m)) {
          return `不支持的请求方法：${value}`
        }
        explicitMethod = m
        return null
      }
      case '-H':
      case '--header':
        parseHeaderLine(headers, value)
        return null
      case '-b':
      case '--cookie':
        addHeader(headers, 'Cookie', value)
        return null
      case '-A':
      case '--user-agent':
        addHeader(headers, 'User-Agent', value)
        return null
      case '-e':
      case '--referer':
        addHeader(headers, 'Referer', value)
        return null
      case '-d':
      case '--data':
      case '--data-raw':
      case '--data-binary':
      case '--data-ascii':
        hasDataFlag = true
        dataParts.push(value)
        return null
      case '--data-urlencode':
        hasDataFlag = true
        dataParts.push(encodeDataUrlencode(value))
        return null
      case '--json':
        hasDataFlag = true
        jsonFlag = true
        dataParts.push(value)
        return null
      case '-F':
      case '--form':
      case '--form-string':
        hasDataFlag = true
        dataParts.push(value)
        return null
      case '--url':
        rawUrl = value
        return null
      default:
        // 其余已知带值选项（如 --proxy、--max-time）安全忽略，避免污染位置参数。
        return null
    }
  }

  for (let i = 1; i < tokens.length; i++) {
    const arg = tokens[i]

    if (endOfOpts) {
      if (!rawUrl) rawUrl = arg
      continue
    }

    if (arg === '--') {
      endOfOpts = true
      continue
    }

    if (arg.startsWith('--')) {
      const eqIdx = arg.indexOf('=')
      if (eqIdx > 2) {
        const opt = arg.slice(0, eqIdx)
        const val = arg.slice(eqIdx + 1)
        const err = applyOption(opt, val)
        if (err) return { ok: false, error: err }
        continue
      }

      if (arg === '--get') {
        forceGet = true
        continue
      }
      if (arg === '--head') {
        headFlag = true
        continue
      }
      if (LONG_VALUE_OPTS.has(arg)) {
        if (i + 1 >= tokens.length) {
          return { ok: false, error: `选项 ${arg} 缺少参数值` }
        }
        const err = applyOption(arg, tokens[++i])
        if (err) return { ok: false, error: err }
        continue
      }
      // 其余长布尔选项（如 --compressed、--location）直接忽略。
      continue
    }

    if (arg.startsWith('-') && arg.length > 1) {
      // 处理单短选项或组合短选项（如 -sSL、-XPOST、-sX POST）。
      for (let j = 1; j < arg.length; j++) {
        const flag = arg[j]
        if (flag === 'G') {
          forceGet = true
          continue
        }
        if (flag === 'I') {
          headFlag = true
          continue
        }
        if (SHORT_VALUE_OPTS.has(flag)) {
          const rest = arg.slice(j + 1)
          let val: string
          if (rest.length > 0) {
            val = rest
          } else if (i + 1 < tokens.length) {
            val = tokens[++i]
          } else {
            return { ok: false, error: `选项 -${flag} 缺少参数值` }
          }
          const err = applyOption(`-${flag}`, val)
          if (err) return { ok: false, error: err }
          break
        }
        // 其余短布尔选项（如 -s、-S、-L、-k、-i）忽略。
      }
      continue
    }

    if (!rawUrl) {
      rawUrl = arg
    }
  }

  const normalizedUrl = normalizeUrl(rawUrl)
  if (!normalizedUrl) {
    return { ok: false, error: 'cURL 命令缺少有效的请求地址' }
  }

  if (jsonFlag) {
    const hasContentType = headers.some((h) => h.key.toLowerCase() === 'content-type')
    const hasAccept = headers.some((h) => h.key.toLowerCase() === 'accept')
    if (!hasContentType) headers.push({ key: 'Content-Type', value: 'application/json' })
    if (!hasAccept) headers.push({ key: 'Accept', value: 'application/json' })
  }

  let finalUrl = normalizedUrl
  let body = dataParts.join('&')
  let method: string

  if (forceGet) {
    method = explicitMethod || 'GET'
    if (body) {
      finalUrl = appendQueryData(finalUrl, body)
      body = ''
    }
  } else if (explicitMethod) {
    method = explicitMethod
  } else if (hasDataFlag) {
    method = 'POST'
  } else if (headFlag) {
    method = 'HEAD'
  } else {
    method = 'GET'
  }

  return { ok: true, method, url: finalUrl, headers, body }
}

function parseRawHttp(normalized: string): ParseRequestResult | null {
  const lines = normalized.split('\n')
  let firstIdx = 0
  while (firstIdx < lines.length && !lines[firstIdx].trim()) {
    firstIdx++
  }
  if (firstIdx >= lines.length) return null

  const requestLine = lines[firstIdx].trim()
  const match = requestLine.match(/^([A-Za-z]+)\s+(\S+)(?:\s+HTTP\/[0-9.]+)?$/)
  if (!match) return null

  const method = match[1].toUpperCase()
  const target = match[2]
  const hasHttpVersion = /\sHTTP\/[0-9.]+$/i.test(requestLine)
  const isFullUrl = /^https?:\/\//i.test(target)
  const isOriginPath = target.startsWith('/')

  if (!SUPPORTED_METHODS.has(method)) {
    return hasHttpVersion ? { ok: false, error: `不支持的请求方法：${match[1]}` } : null
  }
  if (!hasHttpVersion && !isFullUrl && !isOriginPath) {
    return null
  }

  const headers: ParsedHeader[] = []
  let hostHeader = ''
  let bodyStartIdx = -1

  for (let i = firstIdx + 1; i < lines.length; i++) {
    const line = lines[i]
    if (line.trim() === '') {
      bodyStartIdx = i + 1
      break
    }
    const colon = line.indexOf(':')
    if (colon <= 0) {
      return { ok: false, error: '原始 HTTP 请求头格式无效' }
    }
    const key = line.slice(0, colon).trim()
    const value = line.slice(colon + 1).trim()
    const lowerKey = key.toLowerCase()
    if (lowerKey === 'host' || lowerKey === ':authority') {
      if (!hostHeader) hostHeader = value
    }
    addHeader(headers, key, value)
  }

  let finalUrl: string | null
  if (isFullUrl) {
    finalUrl = normalizeUrl(target)
  } else {
    if (!hostHeader) {
      return { ok: false, error: '原始 HTTP 请求缺少 Host 请求头，无法生成完整地址' }
    }
    const scheme = isPlainHttpHost(hostHeader) ? 'http' : 'https'
    const pathPart = target.startsWith('/') ? target : `/${target}`
    finalUrl = normalizeUrl(`${scheme}://${hostHeader}${pathPart}`)
  }

  if (!finalUrl) {
    return { ok: false, error: '请求地址格式无效' }
  }

  const body = bodyStartIdx >= 0 ? lines.slice(bodyStartIdx).join('\n') : ''

  return { ok: true, method, url: finalUrl, headers, body }
}
