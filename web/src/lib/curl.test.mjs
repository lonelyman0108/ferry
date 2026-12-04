import assert from 'node:assert/strict'
import { describe, it } from 'node:test'

import { formatHeaders, parseRequestText } from './curl.ts'

describe('parseRequestText - cURL', () => {
  it('parses multiline Chrome DevTools cURL with single quotes and implicit POST', () => {
    const raw = [
      "curl 'https://api.example.com/portal/user/sign' \\",
      "  -H 'Accept: application/json' \\",
      "  -H 'Authorization: Bearer tok_alpha_beta' \\", // gitleaks:allow
      "  -b 'sid=abc; uid=42' \\",
      "  -A 'MyApp/2.0' \\",
      `  --data-raw '{"deviceId":"dev_abc","flag":true}' \\`,
      '  --compressed',
    ].join('\n')

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'POST')
    assert.equal(res.url, 'https://api.example.com/portal/user/sign')
    assert.deepEqual(res.headers, [
      { key: 'Accept', value: 'application/json' },
      { key: 'Authorization', value: 'Bearer tok_alpha_beta' },
      { key: 'Cookie', value: 'sid=abc; uid=42' },
      { key: 'User-Agent', value: 'MyApp/2.0' },
    ])
    assert.equal(res.body, '{"deviceId":"dev_abc","flag":true}')
  })

  it('parses explicit -X method, double quotes, ANSI-C quoting and escaped single quotes', () => {
    const raw = `$ curl -X PATCH --url "https://api.example.com/profile" \\
  --header='X-Quote: it'\\''s ok' \\
  -H $'X-Special: line1\\tval\\x21' \\
  -d "{\\"name\\":\\"alice\\"}"`

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'PATCH')
    assert.equal(res.url, 'https://api.example.com/profile')
    assert.deepEqual(res.headers, [
      { key: 'X-Quote', value: "it's ok" },
      { key: 'X-Special', value: 'line1\tval!' },
    ])
    assert.equal(res.body, '{"name":"alice"}')
  })

  it('supports -G / --get with multiple -d and --data-urlencode parameters', () => {
    const raw = `curl -G 'https://api.example.com/search?lang=zh' \\
  -d 'page=2' \\
  --data-urlencode 'q=hello world' \\
  --data-urlencode 'plain tag'`

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'GET')
    assert.equal(
      res.url,
      'https://api.example.com/search?lang=zh&page=2&q=hello%20world&plain%20tag',
    )
    assert.equal(res.body, '')
  })

  it('merges Cookie from -H and -b and handles combined short flags', () => {
    const raw = `curl -sSL -XPUT -H 'Cookie: a=1' -b 'b=2' -d 'k=val' --max-time 15 https://api.example.com/items`

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'PUT')
    assert.equal(res.url, 'https://api.example.com/items')
    assert.deepEqual(res.headers, [{ key: 'Cookie', value: 'a=1; b=2' }])
    assert.equal(res.body, 'k=val')
  })

  it('handles --data-binary and --json flags', () => {
    const binRes = parseRequestText(`curl --data-binary 'raw=1&x=2' https://api.example.com/bin`)
    assert.equal(binRes.ok, true)
    if (binRes.ok) {
      assert.equal(binRes.method, 'POST')
      assert.equal(binRes.body, 'raw=1&x=2')
    }

    const jsonRes = parseRequestText(`curl --json '{"ok":true}' https://api.example.com/json`)
    assert.equal(jsonRes.ok, true)
    if (jsonRes.ok) {
      assert.equal(jsonRes.method, 'POST')
      assert.equal(jsonRes.body, '{"ok":true}')
      assert.deepEqual(jsonRes.headers, [
        { key: 'Content-Type', value: 'application/json' },
        { key: 'Accept', value: 'application/json' },
      ])
    }
  })

  it('handles Windows cmd caret continuations and curl.exe', () => {
    const raw = `curl.exe ^"https://api.example.com/check?a=1^&b=2^" ^
  -H ^"Authorization: Bearer tok_win^" ^
  --data-raw ^"^{^\\^"id^\\^":9^}^"`

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'POST')
    assert.equal(res.url, 'https://api.example.com/check?a=1&b=2')
    assert.deepEqual(res.headers, [{ key: 'Authorization', value: 'Bearer tok_win' }])
    assert.equal(res.body, '{"id":9}')
  })

  it('handles colons inside header values, skips HTTP/2 pseudo-headers, -I, and -- separator', () => {
    const raw = `curl --location -H ':authority: api.example.com' -H 'Origin: https://h5.example.com:8443' -e 'https://ref.example.com/' -I -- 'https://api.example.com/ping'`

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'HEAD')
    assert.equal(res.url, 'https://api.example.com/ping')
    assert.deepEqual(res.headers, [
      { key: 'Origin', value: 'https://h5.example.com:8443' },
      { key: 'Referer', value: 'https://ref.example.com/' },
    ])
    assert.equal(res.body, '')
  })

  it('returns error without throwing on malformed cURL inputs', () => {
    for (const bad of [
      '',
      '   ',
      'not a curl or http request',
      "curl 'https://api.example.com/unterminated",
      'curl "https://api.example.com/unterminated',
      "curl $'unterminated",
      'curl -H "Authorization: Bearer x"',
      'curl -X INVALID https://api.example.com/test',
    ]) {
      const res = parseRequestText(bad)
      assert.equal(res.ok, false, `expected failure for: ${bad}`)
      if (!res.ok) {
        assert.ok(res.error.length > 0)
      }
    }
  })
})

describe('parseRequestText - Raw HTTP', () => {
  it('parses Raw HTTP with https inference for domain hosts', () => {
    const raw = [
      'POST /portal/api/sign?src=app HTTP/1.1',
      'Host: gateway.example.com',
      'Authorization: Bearer tok_xyz',
      'Content-Type: application/json',
      '',
      '{"deviceId":"dev_nine"}',
    ].join('\r\n')

    const res = parseRequestText(raw)
    assert.equal(res.ok, true)
    if (!res.ok) return
    assert.equal(res.method, 'POST')
    assert.equal(res.url, 'https://gateway.example.com/portal/api/sign?src=app')
    assert.deepEqual(res.headers, [
      { key: 'Host', value: 'gateway.example.com' },
      { key: 'Authorization', value: 'Bearer tok_xyz' },
      { key: 'Content-Type', value: 'application/json' },
    ])
    assert.equal(res.body, '{"deviceId":"dev_nine"}')
    assert.equal(
      formatHeaders(res.headers),
      'Host: gateway.example.com\nAuthorization: Bearer tok_xyz\nContent-Type: application/json',
    )
  })

  it('infers http for localhost, loopback, and IP hosts', () => {
    for (const host of ['localhost:8080', '127.0.0.1:9000', '192.168.1.10', '[::1]:3000']) {
      const res = parseRequestText(`GET /health HTTP/1.1\nHost: ${host}\n\n`)
      assert.equal(res.ok, true, `expected ok for host ${host}`)
      if (!res.ok) continue
      assert.equal(res.method, 'GET')
      assert.equal(res.url, `http://${host}/health`)
      assert.equal(res.body, '')
    }
  })

  it('supports full URL in request line and fails gracefully when Host is missing', () => {
    const full = parseRequestText('GET https://api.example.com/me HTTP/1.1\nX-Test: yes\n')
    assert.equal(full.ok, true)
    if (full.ok) {
      assert.equal(full.url, 'https://api.example.com/me')
      assert.deepEqual(full.headers, [{ key: 'X-Test', value: 'yes' }])
    }

    const noHost = parseRequestText('POST /me HTTP/1.1\nX-Test: yes\n\nhello')
    assert.equal(noHost.ok, false)
  })
})
