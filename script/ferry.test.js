// ferry.js 的测试：用 Node 内置的 test 和 vm 模拟各客户端的脚本环境，不依赖第三方包。
// 运行：node --test script/
'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const code = fs.readFileSync(path.join(__dirname, 'ferry.js'), 'utf8');
const cases = JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'internal', 'rules', 'testdata', 'extract_cases.json'), 'utf8')).cases;

function load() {
  const holder = {};
  vm.runInNewContext(code, { __FERRY_TEST__: holder, setTimeout, clearTimeout });
  return holder.exports;
}

test('共享样例：匹配与取值和服务端一致', () => {
  const f = load();
  for (const c of cases) {
    const req = { method: c.request.method, url: c.request.url, headers: c.request.headers || {}, body: c.request.body };
    if (c.matcher) {
      const m = { host: c.matcher.host, path: c.matcher.path_regex, method: c.matcher.method };
      assert.equal(f.matchRequest(m, req), c.match, c.name);
    }
    if (c.field) {
      const v = f.extractField({ in: c.field.in, path: c.field.path, regex_on: c.field.regex_on }, req);
      assert.equal(v !== undefined, c.ok, c.name);
      if (c.ok) assert.equal(v, c.value, c.name);
    }
  }
});

// 和服务端 BuildScriptRules 对九号示例的输出同形。
const RULES = {
  sources: [
    {
      key: 'ninebot',
      name: '九号出行',
      notify: 'always',
      min_interval: 60,
      matchers: [
        { name: 'gateway', host: 'cn-cbu-gateway.ninebot.com', path: '^/portal/api/' },
        { name: 'sign', host: 'cn-cbu-gateway.ninebot.com', path: '^/portal/api/user-sign/v2/sign$', method: 'POST', body: true },
      ],
      fields: [
        { key: 'authorization', matcher: 'gateway', in: 'header', path: 'Authorization' },
        { key: 'device_id', matcher: 'sign', in: 'body_json', path: 'deviceId' },
      ],
    },
  ],
};

const BASE = 'http://192.168.1.10:8080';
const FALLBACK = 'https://ferry.example.com';
const PLAIN_SCOPE = load().storageScope({ base: BASE, token: 'fs_tok' });
const scopedPlain = (suffix) => `ferry.${PLAIN_SCOPE}.${suffix}`;
const SIGN = {
  method: 'POST',
  url: 'https://cn-cbu-gateway.ninebot.com/portal/api/user-sign/v2/sign',
  headers: { authorization: 'eyJhbGciOiJIUzI1NiJ9.e30.sig', 'Content-Type': 'application/json' },
  body: '{"deviceId":"DEV-001"}',
};

// fakeServer 模拟平台：记录收到的请求，按路径返回。
function fakeServer(opts = {}) {
  const calls = [];
  function handle(req) {
    calls.push(req);
    if (opts.onRequest) {
      const custom = opts.onRequest(req);
      if (custom) return custom;
    }
    if (opts.down && req.url.startsWith(BASE)) return { error: 'connection refused' };
    if (opts.hang) return { hang: true };
    if (req.headers['X-Ferry-Subscription'] !== 'fs_tok') return { status: 401, headers: {}, body: '{}' };
    if (req.url.endsWith('/api/v1/rules')) {
      if (req.headers['If-None-Match'] === '"e1"') return { status: 304, headers: { ETag: '"e1"' }, body: '' };
      return { status: 200, headers: { ETag: '"e1"' }, body: JSON.stringify(opts.rules || RULES) };
    }
    if (req.url.endsWith('/api/v1/sync')) return { status: 200, headers: {}, body: '{"result":"accepted","message":"已保存新版本"}' };
    return { status: 404, headers: {}, body: '' };
  }
  return { calls, handle, syncs: () => calls.filter((c) => c.url.endsWith('/api/v1/sync')) };
}

// makeClient 按客户端构造脚本能看到的全局变量。store 跨多次运行保留，模拟手机上的持久化存储。
function makeClient(kind, server, store, request, args) {
  const notes = [];
  const httpCalls = [];
  const argString = args || `base=${encodeURIComponent(BASE)}&token=fs_tok`;
  const ctx = { setTimeout, clearTimeout, $request: request };
  function respond(r, cb) {
    if (r.hang) return;
    setImmediate(() => (r.error ? cb(r.error) : cb(null, { status: r.status, headers: r.headers }, r.body)));
  }
  if (kind === 'qx') {
    ctx.$task = {
      fetch(req) {
        httpCalls.push(req);
        const r = server.handle({ url: req.url, method: req.method, headers: req.headers || {}, body: req.body });
        return new Promise((resolve, reject) => {
          if (r.hang) return;
          setImmediate(() => (r.error ? reject({ error: r.error }) : resolve({ statusCode: r.status, headers: r.headers, body: r.body })));
        });
      },
    };
    ctx.$prefs = { valueForKey: (k) => store.get(k) ?? null, setValueForKey: (v, k) => (store.set(k, v), true) };
    ctx.$notify = (t, s, b) => notes.push([t, s, b]);
    ctx.$environment = { sourcePath: `${BASE}/script/ferry.js#${argString}` };
  } else {
    const client = {};
    for (const m of ['get', 'post']) {
      client[m] = (opts, cb) => {
        httpCalls.push({ ...opts, method: m.toUpperCase() });
        respond(server.handle({ url: opts.url, method: m.toUpperCase(), headers: opts.headers || {}, body: opts.body }), cb);
      };
    }
    ctx.$httpClient = client;
    ctx.$persistentStore = { read: (k) => store.get(k) ?? null, write: (v, k) => (store.set(k, v), true) };
    ctx.$notification = { post: (t, s, b) => notes.push([t, s, b]) };
    ctx.$argument = argString;
    if (kind === 'loon') ctx.$loon = 'Loon';
    if (kind === 'surge') ctx.$environment = { 'surge-version': '5.0' };
    if (kind === 'stash') ctx.$environment = { 'stash-version': '3.0' };
  }
  return { ctx, notes, httpCalls };
}

// assertDoneOnce 断言 $done 恰好被调用一次，参数是空对象。沙箱里的对象原型不同，按 JSON 比较。
function assertDoneOnce(dones) {
  assert.equal(JSON.stringify(dones), '[{}]');
}

// runScript 执行一次脚本，等到 $done 被调用；返回调用参数和次数。
function runScript(c) {
  return new Promise((resolve, reject) => {
    const dones = [];
    c.ctx.$done = (v) => {
      dones.push(v);
      setTimeout(() => resolve(dones), 50);
    };
    const timer = setTimeout(() => reject(new Error('脚本没有调用 $done')), 12000);
    timer.unref();
    vm.runInNewContext(code, c.ctx);
  });
}

for (const kind of ['surge', 'loon', 'qx', 'stash', 'egern']) {
  test(`${kind}：取到字段后回传一次，值不变时不再回传`, async () => {
    const server = fakeServer();
    const store = new Map();
    const c1 = makeClient(kind, server, store, { ...SIGN });
    assertDoneOnce(await runScript(c1));
    const syncs = server.syncs();
    assert.equal(syncs.length, 1);
    const body = JSON.parse(syncs[0].body);
    assert.equal(body.source, 'ninebot');
    assert.deepEqual(body.fields, { authorization: 'eyJhbGciOiJIUzI1NiJ9.e30.sig', device_id: 'DEV-001' });
    assert.equal(c1.notes.length, 1);
    assert.equal(c1.notes[0][0], 'Ferry · 九号出行');
    assert.ok(!c1.notes[0][2].includes('DEV-001'), '通知里不能有字段值');
    if (kind === 'loon') assert.equal(c1.httpCalls[0].timeout, 3000, 'Loon 的超时单位是毫秒');
    if (kind === 'surge') assert.equal(c1.httpCalls[0].timeout, 3);

    const c2 = makeClient(kind, server, store, { ...SIGN });
    assertDoneOnce(await runScript(c2));
    assert.equal(server.syncs().length, 1, '值没变不应再回传');
    assert.equal(server.calls.filter((x) => x.url.endsWith('/rules')).length, 1, '缓存未过期时不应再拉规则');
  });
}

test('不匹配的请求直接放行', async () => {
  const server = fakeServer();
  const c = makeClient('surge', server, new Map(), { method: 'GET', url: 'https://www.apple.com/', headers: {} });
  assertDoneOnce(await runScript(c));
  assert.equal(server.syncs().length, 0);
});

test('平台连不上、也没有规则缓存时直接放行', async () => {
  const server = fakeServer({ down: true });
  const c = makeClient('surge', server, new Map(), { ...SIGN });
  assertDoneOnce(await runScript(c));
  assert.equal(server.syncs().length, 0);
  assert.equal(c.notes.length, 0, '不知道是哪个来源，不发通知');
});

test('有规则缓存但回传失败时放行，并在手机上提示失败', async () => {
  const store = new Map([[scopedPlain('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: Date.now(), rules: RULES })]]);
  const c = makeClient('surge', fakeServer({ down: true }), store, { ...SIGN });
  assertDoneOnce(await runScript(c));
  assert.equal(c.notes.length, 1);
  assert.equal(c.notes[0][1], '回传失败');
  assert.ok(!store.has(scopedPlain('last.ninebot')), '失败时不记录，下次还会重试');
});

test('主地址连不上时改用备用地址', async () => {
  const server = fakeServer({ down: true });
  const args = `base=${encodeURIComponent(BASE)}&fallback=${encodeURIComponent('https://ferry.example.com')}&token=fs_tok`;
  const c = makeClient('surge', server, new Map(), { ...SIGN }, args);
  assertDoneOnce(await runScript(c));
  const syncs = server.syncs().filter((x) => x.url.startsWith('https://ferry.example.com'));
  assert.equal(syncs.length, 1);
});

test('平台无响应时超时放行', async () => {
  const server = fakeServer({ hang: true });
  const c = makeClient('surge', server, new Map(), { ...SIGN });
  const started = Date.now();
  assertDoneOnce(await runScript(c));
  assert.ok(Date.now() - started < 9000, '应在超时后放行');
});

test('缺少参数时直接放行', async () => {
  const server = fakeServer();
  const c = makeClient('surge', server, new Map(), { ...SIGN }, 'token=fs_tok');
  assertDoneOnce(await runScript(c));
  assert.equal(server.calls.length, 0);
});

test('脚本内部出错也放行', async () => {
  const server = fakeServer();
  const req = { ...SIGN };
  Object.defineProperty(req, 'headers', { get() { throw new Error('boom'); } });
  const c = makeClient('surge', server, new Map(), req);
  assertDoneOnce(await runScript(c));
});

test('规则缓存过期后带 ETag 重新拉取，304 时沿用缓存', async () => {
  const server = fakeServer();
  const store = new Map();
  await runScript(makeClient('surge', server, store, { method: 'GET', url: 'https://www.apple.com/', headers: {} }));
  const cached = JSON.parse(store.get(scopedPlain('rules')));
  cached.fetchedAt = 0;
  store.set(scopedPlain('rules'), JSON.stringify(cached));
  const c = makeClient('surge', server, store, { ...SIGN });
  assertDoneOnce(await runScript(c));
  const ruleCalls = server.calls.filter((x) => x.url.endsWith('/rules'));
  assert.equal(ruleCalls.length, 2);
  assert.equal(ruleCalls[1].headers['If-None-Match'], '"e1"');
  assert.equal(server.syncs().length, 1, '304 时用缓存的规则照样能回传');
});

const transportCases = JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'internal', 'transport', 'testdata', 'sealed_cases.json'), 'utf8'));
const hex = (b) => Buffer.from(b).toString('hex');

test('传输加密共享样例：子密钥与服务端一致', () => {
  const f = load();
  for (const c of transportCases.keys) {
    const k = f.transportKeys(c.key);
    assert.equal(hex(k.up), c.up, c.key);
    assert.equal(hex(k.down), c.down, c.key);
  }
  for (const c of transportCases.invalid_keys) assert.equal(f.transportKeys(c.key), null, c.name);
});

test('传输加密共享样例：加密结果与服务端逐字节一致，且能解开', () => {
  const f = load();
  for (const c of transportCases.sealed) {
    const k = f.transportKeys(c.key)[c.dir];
    const nonce = new Uint8Array(Buffer.from(c.nonce, 'hex'));
    assert.equal(f.sealMessage(k, nonce, c.plaintext), c.sealed, c.name);
    const opened = f.openMessage(k, c.sealed);
    assert.ok(opened, c.name);
    assert.equal(opened.plaintext, c.plaintext, c.name);
    assert.equal(hex(opened.nonce), c.nonce, c.name);
  }
});

test('传输加密共享样例：篡改、错钥、错方向、格式不对都解不开', () => {
  const f = load();
  for (const c of transportCases.invalid) {
    assert.equal(f.openMessage(f.transportKeys(c.key)[c.dir], c.sealed), null, c.name);
  }
});

test('UTF-8 编解码与 Node 一致，不合法的字节拒绝', () => {
  const f = load();
  for (const s of ['', 'ascii', '中文', 'é', '✅', '𝄞🙂', '\u0000\u007f\u0080\u07ff\u0800\ufffd', '落单\ud800代理']) {
    assert.equal(hex(f.utf8Encode(s)), hex(Buffer.from(s, 'utf8')), JSON.stringify(s));
    assert.equal(f.utf8Decode(f.utf8Encode(s)), Buffer.from(s, 'utf8').toString('utf8'), JSON.stringify(s));
  }
  for (const b of [[0x80], [0xc0, 0x80], [0xe0, 0x80, 0x80], [0xed, 0xa0, 0x80], [0xf4, 0x90, 0x80, 0x80], [0xe4, 0xb8], [0xff]]) {
    assert.equal(f.utf8Decode(new Uint8Array(b)), null, hex(b));
  }
});

test('base64url 解码：与 Node 一致，非规范写法拒绝', () => {
  const f = load();
  for (let n = 0; n < 40; n++) {
    const b = Buffer.alloc(n, 0).map((_, i) => (i * 37 + n) & 255);
    assert.equal(hex(f.b64urlDecode(b.toString('base64url'))), hex(b), String(n));
  }
  // 依次是：长度不对、带填充、标准 base64 字符、末尾多余位不为零（两种长度）。
  for (const s of ['A', 'AB=', 'AB+/', 'AB', 'AAB']) assert.equal(f.b64urlDecode(s), null, s);
});

// ---------- 加密通道 ----------

const KID = 'abcdefghijklmnop';
const KEY = Buffer.alloc(32, 7).toString('base64url');
const SEALED_SCOPE = load().storageScope({ base: BASE, kid: KID });
const scopedSealed = (suffix) => `ferry.${SEALED_SCOPE}.${suffix}`;
const SEALED_FP = load().fnv1a(`${KID}:${KEY}`);

// sealedServer 模拟平台的加密入口：用同一套加解密函数解开请求、检查重放、按 op 回复。
// opts.mode 可以是 'gone'（订阅已切回明文）、'clock'（时间超窗）、'garbage'（回复解不开）、'wrongRe'（回复对应别的请求）。
function sealedServer(opts = {}) {
  const f = load();
  const keys = f.transportKeys(opts.key || KEY);
  const calls = [];
  const opened = [];
  const seen = new Set();
  function handle(req) {
    calls.push(req);
    if (!req.url.endsWith('/api/v1/sealed')) return { status: 404, headers: {}, body: '' };
    if (req.headers['X-Ferry-Kid'] !== KID) return { status: 401, headers: {}, body: '{}' };
    const o = f.openMessage(keys.up, req.body);
    if (!o) return { status: 401, headers: {}, body: '{}' };
    const msg = JSON.parse(o.plaintext);
    opened.push({ msg, length: Buffer.byteLength(o.plaintext) });
    const re = f.b64urlEncode(o.nonce);
    let rep;
    if (seen.has(re)) rep = { status: 409 };
    else if (opts.mode === 'gone') rep = { status: 410, body: { error: 'gone' } };
    else if (opts.mode === 'clock') rep = { status: 409, time: Date.now() };
    else if (msg.op === 'ping') rep = { status: 200, body: { ok: true } };
    else if (msg.op === 'rules') rep = msg.etag === '"e1"' ? { status: 304, etag: '"e1"' } : { status: 200, etag: '"e1"', body: RULES };
    else if (msg.op === 'sync') rep = { status: 200, body: { result: 'accepted', message: '收到 2 个新值' } };
    else rep = { status: 400 };
    seen.add(re);
    rep.v = 1;
    rep.re = opts.mode === 'wrongRe' ? 'AAAA' : re;
    if (opts.mode === 'garbage') return { status: 200, headers: {}, body: 'f1.AAAA' };
    const nonce = new Uint8Array(24).map(() => Math.floor(Math.random() * 256));
    return { status: 200, headers: {}, body: f.sealMessage(keys.down, nonce, JSON.stringify(rep)) };
  }
  return { calls, opened, handle, ops: () => opened.map((x) => x.msg.op) };
}

function sealedArgs(key) {
  return `base=${encodeURIComponent(BASE)}&kid=${KID}&mode=sealed` + (key === undefined ? `&key=${KEY}` : `&key=${key}`);
}

for (const kind of ['surge', 'loon', 'stash', 'egern']) {
  test(`${kind}：加密通道先 ping，再拉规则、回传；报文里没有明文`, async () => {
    const server = sealedServer();
    const store = new Map();
    const c1 = makeClient(kind, server, store, { ...SIGN }, sealedArgs());
    assertDoneOnce(await runScript(c1));
    assert.deepEqual(server.ops(), ['ping', 'rules', 'sync']);
    for (const call of server.calls) {
      assert.ok(call.body.startsWith('f1.'), '请求正文应是密文');
      assert.ok(!call.body.includes('DEV-001') && !call.body.includes('ninebot'), '密文里不能有明文');
      assert.equal(call.headers['X-Ferry-Subscription'], undefined, '加密通道不带订阅令牌');
    }
    for (const o of server.opened) assert.equal(o.length % 256, 0, '请求明文应补齐到 256 的整数倍');
    assert.equal(server.opened[2].msg.body.fields.device_id, 'DEV-001');
    assert.deepEqual(c1.notes.map((n) => n[1]), ['传输已加密', '收到 2 个新值']);
    assert.equal(store.get(scopedSealed('sealed')), '1');
    assert.equal(store.get('ferry.sealed'), undefined, '新版本不应再写入全局未隔离键');

    const c2 = makeClient(kind, server, store, { ...SIGN }, sealedArgs());
    assertDoneOnce(await runScript(c2));
    assert.deepEqual(server.ops(), ['ping', 'rules', 'sync'], '密钥没变不再 ping，值没变不再回传');
  });
}

test('加密通道：规则缓存过期后带 ETag 拉取，304 时沿用缓存', async () => {
  const server = sealedServer();
  const store = new Map();
  await runScript(makeClient('surge', server, store, { method: 'GET', url: 'https://www.apple.com/', headers: {} }, sealedArgs()));
  const cached = JSON.parse(store.get(scopedSealed('rules')));
  cached.fetchedAt = 0;
  store.set(scopedSealed('rules'), JSON.stringify(cached));
  assertDoneOnce(await runScript(makeClient('surge', server, store, { ...SIGN }, sealedArgs())));
  assert.deepEqual(server.ops(), ['ping', 'rules', 'rules', 'sync']);
  assert.equal(server.opened[2].msg.etag, '"e1"');
});

test('加密通道：密钥填错时 ping 失败即中止，不继续发 rules/sync 且不重复提示', async () => {
  const server = sealedServer({ key: Buffer.alloc(32, 9).toString('base64url') });
  const store = new Map([[scopedSealed('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: Date.now(), rules: RULES })]]);
  const c1 = makeClient('surge', server, store, { ...SIGN }, sealedArgs());
  assertDoneOnce(await runScript(c1));
  assert.equal(server.calls.length, 1, 'ping 401 后不应再发起无意义的 rules/sync 请求');
  assert.deepEqual(c1.notes.map((n) => n[1]), ['传输密钥错误']);
  assert.ok(!store.has(scopedSealed('last.ninebot')));
  const c2 = makeClient('surge', server, store, { ...SIGN }, sealedArgs());
  assertDoneOnce(await runScript(c2));
  assert.equal(server.calls.length, 2);
  assert.equal(c2.notes.length, 0, '一小时内不重复提示');
});

test('加密通道：没填密钥（含未替换的占位符和默认占位值）时不联网，只提示一次且不写降级标记', async () => {
  for (const key of ['', '未填写', '{{{key}}}', '${args.key}', '{key}']) {
    const server = sealedServer();
    const store = new Map();
    const c = makeClient('surge', server, store, { ...SIGN }, sealedArgs(key));
    assertDoneOnce(await runScript(c));
    assert.equal(server.calls.length, 0, key);
    assert.deepEqual(c.notes.map((n) => n[1]), ['尚未填写传输密钥'], key);
    assert.equal(store.get(scopedSealed('sealed')), undefined, key);
    assert.equal(store.get('ferry.sealed'), undefined, key);
  }
});

test('加密通道：走过加密后，参数被改成明文也不发明文', async () => {
  const server = sealedServer();
  const store = new Map();
  await runScript(makeClient('surge', server, store, { ...SIGN }, sealedArgs()));
  const plain = fakeServer();
  const args = `base=${encodeURIComponent(BASE)}&token=fs_tok&kid=${KID}`;
  const c = makeClient('surge', plain, store, { ...SIGN, headers: { ...SIGN.headers, authorization: 'changed' } }, args);
  assertDoneOnce(await runScript(c));
  assert.equal(plain.calls.length, 0, '不能退回明文');
  assert.deepEqual(c.notes.map((n) => n[1]), ['尚未填写传输密钥']);
});

test('加密通道：回复解不开或对应别的请求时按失败处理，且 ping 失败不再发 sync', async () => {
  for (const mode of ['garbage', 'wrongRe']) {
    // 场景一：首次 ping 即收到损坏回复，应中止且不发后续 sync。
    const s1 = sealedServer({ mode });
    const store1 = new Map([
      [scopedSealed('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: Date.now(), rules: RULES })],
      [scopedSealed('keyfp'), 'x'],
    ]);
    const c1 = makeClient('surge', s1, store1, { ...SIGN }, sealedArgs());
    assertDoneOnce(await runScript(c1));
    assert.equal(s1.calls.length, 1, `${mode}: ping 失败后不应继续发起 sync`);
    assert.deepEqual(c1.notes.map((n) => n[1]), ['加密连接失败'], mode);
    assert.ok(c1.notes[0][2].startsWith('响应校验失败'), mode);
    assert.ok(!store1.has(scopedSealed('last.ninebot')), mode);

    // 场景二：keyfp 已匹配（跳过 ping），sync 收到损坏回复时提示回传失败。
    const s2 = sealedServer({ mode });
    const store2 = new Map([
      [scopedSealed('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: Date.now(), rules: RULES })],
      [scopedSealed('keyfp'), SEALED_FP],
    ]);
    const c2 = makeClient('surge', s2, store2, { ...SIGN }, sealedArgs());
    assertDoneOnce(await runScript(c2));
    assert.equal(s2.calls.length, 1, mode);
    assert.deepEqual(c2.notes.map((n) => n[1]), ['回传失败'], mode);
    assert.ok(c2.notes[0][2].startsWith('响应校验失败'), mode);
    assert.ok(!store2.has(scopedSealed('last.ninebot')), mode);
  }
});

test('加密通道：订阅切回明文（410）时清掉本地与旧版记录并提示重装，不再发后续请求', async () => {
  const store = new Map([['ferry.sealed', '1'], ['ferry.keyfp', 'x']]);
  const srv = sealedServer({ mode: 'gone' });
  const c = makeClient('surge', srv, store, { ...SIGN }, sealedArgs());
  assertDoneOnce(await runScript(c));
  assert.equal(srv.calls.length, 1, 'ping 410 后应立即中止');
  assert.ok(c.notes.some((n) => n[1] === '订阅已切换为明文传输'));
  assert.equal(store.get(scopedSealed('sealed')), '', '隔离命名空间的加密记录应清掉');
  assert.equal(store.get('ferry.sealed'), '', '旧版全局加密记录也应清掉');
  // 重新安装成明文模块后（参数里有令牌、没有密钥），同一台手机能正常走明文。
  const plain = fakeServer();
  assertDoneOnce(await runScript(makeClient('surge', plain, store, { ...SIGN })));
  assert.equal(plain.syncs().length, 1);
});

test('加密通道：时间超窗时提示校时并中止后续请求', async () => {
  const srv = sealedServer({ mode: 'clock' });
  const store = new Map([[scopedSealed('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: Date.now(), rules: RULES })]]);
  const c = makeClient('surge', srv, store, { ...SIGN }, sealedArgs());
  assertDoneOnce(await runScript(c));
  assert.equal(srv.calls.length, 1, 'ping 409 后不应再发 sync');
  assert.deepEqual(c.notes.map((n) => n[1]), ['设备时间不准确']);
});

test('nonce：有安全随机数时用它，没有时拼出来也不重复', () => {
  const holder = {};
  vm.runInNewContext(code, { __FERRY_TEST__: holder, setTimeout, clearTimeout });
  const f = holder.exports;
  const store = new Map();
  const env = { read: (k) => store.get(k) ?? null, write: (v, k) => store.set(k, v) };
  const seen = new Set();
  for (let i = 0; i < 1000; i++) seen.add(Buffer.from(f.makeNonce({}, env)).toString('hex'));
  assert.equal(seen.size, 1000);
  assert.equal(store.get('ferry.nonce'), '1000');
  let used = 0;
  const g = { crypto: { getRandomValues: (a) => (used++, a.fill(5)) } };
  assert.equal(Buffer.from(f.makeNonce(g, env)).toString('hex'), '05'.repeat(24));
  assert.equal(used, 1);
});

test('loon：$argument 是对象（新参数语法）时照样走加密通道', async () => {
  const server = sealedServer();
  const c = makeClient('loon', server, new Map(), { ...SIGN });
  c.ctx.$argument = { base: BASE, fallback: '', kid: KID, mode: 'sealed', key: KEY };
  assertDoneOnce(await runScript(c));
  assert.deepEqual(server.ops(), ['ping', 'rules', 'sync']);
});

// ---------- 按字段去重与最短回传间隔 ----------

function withClock(client, nowFn) {
  class FakeDate extends Date {
    static now() {
      return nowFn();
    }
  }
  client.ctx.Date = FakeDate;
  return client;
}

const STATUS = {
  method: 'GET',
  url: 'https://cn-cbu-gateway.ninebot.com/portal/api/user-sign/v2/status',
  headers: { authorization: 'eyJhbGciOiJIUzI1NiJ9.e30.sig' },
};

test('多匹配规则：新字段不被其他字段的最短间隔拦截，重复命中也不来回重传', async () => {
  const server = fakeServer();
  const store = new Map();
  let now = 1700000000000;

  // 第一次命中 gateway，只取到 authorization。
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...STATUS }), () => now)));
  assert.equal(server.syncs().length, 1);
  assert.deepEqual(JSON.parse(server.syncs()[0].body).fields, { authorization: 'eyJhbGciOiJIUzI1NiJ9.e30.sig' });
  const rawFirst = store.get(scopedPlain('last.ninebot'));
  assert.ok(rawFirst && !rawFirst.includes('eyJhbGciOiJIUzI1NiJ9'), '本地去重记录不能存原文');
  const savedFirst = JSON.parse(rawFirst);
  assert.equal(savedFirst.fields.authorization.at, now);
  assert.equal(savedFirst.fields.device_id, undefined);

  // 2 秒后（仍在 60 秒间隔内）命中 gateway + sign，新增 device_id 应立即回传。
  now += 2000;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }), () => now)));
  assert.equal(server.syncs().length, 2, '新增字段不应被已有字段的最短间隔拦住');
  assert.deepEqual(JSON.parse(server.syncs()[1].body).fields, {
    authorization: 'eyJhbGciOiJIUzI1NiJ9.e30.sig',
    device_id: 'DEV-001',
  });
  const rawSecond = store.get(scopedPlain('last.ninebot'));
  assert.ok(!rawSecond.includes('DEV-001') && !rawSecond.includes('eyJhbGciOiJIUzI1NiJ9'), '本地去重记录不能存原文');
  const savedSecond = JSON.parse(rawSecond);
  assert.equal(savedSecond.fields.authorization.at, 1700000000000, '未变化字段的冷却起点不应被其他字段重置');
  assert.equal(savedSecond.fields.device_id.at, 1700000002000);

  // 3 秒时再次只命中 gateway 且值未变，应去重，不与 sign 互相顶掉哈希。
  now += 1000;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...STATUS }), () => now)));
  assert.equal(server.syncs().length, 2, '重复命中 gateway 且值未变时应去重');

  // 4 秒时再次命中 gateway + sign 且值未变，仍应去重。
  now += 1000;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }), () => now)));
  assert.equal(server.syncs().length, 2);
});

test('同字段间隔内变化仍按该字段自身冷却时间限流，且不影响其他字段', async () => {
  const server = fakeServer();
  const store = new Map();
  let now = 1700000000000;

  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...STATUS }), () => now)));
  now += 2000;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }), () => now)));
  assert.equal(server.syncs().length, 2);

  // 10 秒时 authorization 变化，未满 60 秒间隔，应限流。
  now = 1700000010000;
  const rotatedStatus = { ...STATUS, headers: { authorization: 'eyJhbGciOiJIUzI1NiJ9.next.sig' } };
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, rotatedStatus), () => now)));
  assert.equal(server.syncs().length, 2, '同一字段在最短间隔内变化应被限流');

  // 15 秒时 device_id 变化，距自身上次上报仅 13 秒，应限流。
  now = 1700000015000;
  const rotatedDevice = { ...SIGN, body: '{"deviceId":"DEV-002"}' };
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, rotatedDevice), () => now)));
  assert.equal(server.syncs().length, 2, 'device_id 自身间隔内变化应被限流');

  // 60 秒时距 authorization 上次上报已满 60 秒，应放行并保留 device_id 记录。
  now = 1700000060000;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, rotatedStatus), () => now)));
  assert.equal(server.syncs().length, 3);
  assert.deepEqual(JSON.parse(server.syncs()[2].body).fields, { authorization: 'eyJhbGciOiJIUzI1NiJ9.next.sig' });
  const afterAuth = JSON.parse(store.get(scopedPlain('last.ninebot')));
  assert.ok(afterAuth.fields.device_id, '只回传部分字段时应保留同来源其他字段的记录');

  // 61 秒时带上已更新的 authorization 和未变化的 device_id，应去重。
  now = 1700000061000;
  const sameDeviceNewAuth = { ...SIGN, headers: { ...SIGN.headers, authorization: 'eyJhbGciOiJIUzI1NiJ9.next.sig' } };
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, sameDeviceNewAuth), () => now)));
  assert.equal(server.syncs().length, 3);

  // 62 秒时距 device_id 上次上报（2 秒）已满 60 秒，即使 authorization 刚在 2 秒前上报，device_id 变化仍应放行。
  now = 1700000062000;
  const newDeviceNewAuth = { ...rotatedDevice, headers: { ...SIGN.headers, authorization: 'eyJhbGciOiJIUzI1NiJ9.next.sig' } };
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, newDeviceNewAuth), () => now)));
  assert.equal(server.syncs().length, 4);
  assert.deepEqual(JSON.parse(server.syncs()[3].body).fields, {
    authorization: 'eyJhbGciOiJIUzI1NiJ9.next.sig',
    device_id: 'DEV-002',
  });
});

test('最短间隔为 0 时多匹配规则交替命中不发生哈希乒乓', async () => {
  const splitRules = {
    sources: [
      {
        key: 'split',
        name: '双规则来源',
        notify: 'always',
        min_interval: 0,
        matchers: [
          { name: 'alpha', host: 'api.example.com', path: '^/alpha$' },
          { name: 'beta', host: 'api.example.com', path: '^/beta$' },
        ],
        fields: [
          { key: 'field_alpha', matcher: 'alpha', in: 'header', path: 'X-Alpha' },
          { key: 'field_beta', matcher: 'beta', in: 'header', path: 'X-Beta' },
        ],
      },
    ],
  };
  const server = fakeServer({ rules: splitRules });
  const store = new Map();
  let now = 1700000000000;
  const reqAlpha = { method: 'GET', url: 'https://api.example.com/alpha', headers: { 'X-Alpha': 'aaa' } };
  const reqBeta = { method: 'GET', url: 'https://api.example.com/beta', headers: { 'X-Beta': 'bbb' } };

  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, reqAlpha), () => now)));
  now += 500;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, reqBeta), () => now)));
  assert.equal(server.syncs().length, 2);

  // 交替重复命中两个规则且值不变，应全部去重。
  now += 500;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, reqAlpha), () => now)));
  now += 500;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, reqBeta), () => now)));
  assert.equal(server.syncs().length, 2, '交替命中不同规则且值未变不应反复回传');

  // 值变化时因间隔为 0 应立即回传，且不影响另一字段的去重。
  now += 500;
  const reqAlphaNext = { method: 'GET', url: 'https://api.example.com/alpha', headers: { 'X-Alpha': 'aaa-next' } };
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, reqAlphaNext), () => now)));
  assert.equal(server.syncs().length, 3);
  now += 500;
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, reqBeta), () => now)));
  assert.equal(server.syncs().length, 3);
});

test('旧版来源级去重记录与异常存储数据兼容迁移且不抛错', async () => {
  const baseTime = 1700000000000;
  const samples = [
    JSON.stringify({ hash: 'deadbeef', at: baseTime }),
    '[]',
    '123',
    '{"fields":"bad"}',
    '{"fields":{"authorization":null,"device_id":{"hash":1,"at":"bad"}}}',
  ];

  for (const legacy of samples) {
    const server = fakeServer();
    let now = baseTime + 1000;
    const store = new Map([['ferry.last.ninebot', legacy]]);
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }), () => now)));
    assert.equal(server.syncs().length, 1, legacy);
    const migrated = JSON.parse(store.get(scopedPlain('last.ninebot')));
    assert.equal(typeof migrated.fields.authorization.hash, 'string', legacy);
    assert.equal(migrated.fields.authorization.at, now, legacy);
    assert.equal(migrated.fields.device_id.at, now, legacy);

    // 迁移后同值请求应正常去重。
    now += 1000;
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }), () => now)));
    assert.equal(server.syncs().length, 1, legacy);
  }
});

// ---------- 命名空间隔离、熔断故障转移、降级提示与 JSON 安全扫描 ----------

test('多订阅共享持久化存储时按命名空间隔离，互不覆盖状态', async () => {
  const store = new Map();
  const serverSealed = sealedServer();
  assertDoneOnce(await runScript(makeClient('surge', serverSealed, store, { ...SIGN }, sealedArgs())));
  assert.equal(serverSealed.ops().length, 3);

  // 同设备另装一份明文订阅（不同 token），不应受加密订阅的 sealed 标记或去重记录影响。
  const serverPlain = fakeServer();
  assertDoneOnce(await runScript(makeClient('surge', serverPlain, store, { ...SIGN })));
  assert.equal(serverPlain.syncs().length, 1, '另一份明文订阅应独立完成首次回传');
  assert.ok(store.has(scopedSealed('rules')) && store.has(scopedPlain('rules')));
  assert.notEqual(scopedSealed('rules'), scopedPlain('rules'));
  assert.ok(store.has(scopedSealed('last.ninebot')) && store.has(scopedPlain('last.ninebot')));
});

test('旧版全局键升级兼容回退：未写隔离键时继承去重记录与密钥指纹', async () => {
  const f = load();
  const now = 1700000000000;
  // 旧版 ferry.last.ninebot 已记录相同字段哈希，升级后首次命中不应重复回传。
  const server = fakeServer();
  const store = new Map([
    [
      'ferry.last.ninebot',
      JSON.stringify({
        fields: {
          authorization: { hash: f.fnv1a('eyJhbGciOiJIUzI1NiJ9.e30.sig'), at: now - 1000 },
          device_id: { hash: f.fnv1a('DEV-001'), at: now - 1000 },
        },
      }),
    ],
  ]);
  assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }), () => now)));
  assert.equal(server.syncs().length, 0, '回退读取旧版去重记录后不应重复回传');

  // 旧版 ferry.keyfp 匹配当前密钥指纹时，升级后应跳过 ping 并写入隔离 keyfp。
  const srvSealed = sealedServer();
  const storeSealed = new Map([['ferry.sealed', '1'], ['ferry.keyfp', SEALED_FP]]);
  assertDoneOnce(await runScript(makeClient('surge', srvSealed, storeSealed, { ...SIGN }, sealedArgs())));
  assert.deepEqual(srvSealed.ops(), ['rules', 'sync'], '旧版指纹已匹配时不应重复 ping');
  assert.equal(storeSealed.get(scopedSealed('keyfp')), SEALED_FP);
});

test('加密降级或缺少密钥编号时弹出限频可见通知，不静默放行', async () => {
  let now = 1700000000000;
  const plain = fakeServer();
  // 旧版已记过 ferry.sealed = 1，但参数被篡改为明文（无 kid、无 key）。
  const store = new Map([['ferry.sealed', '1']]);
  const c1 = withClock(makeClient('surge', plain, store, { ...SIGN }), () => now);
  assertDoneOnce(await runScript(c1));
  assert.equal(plain.calls.length, 0, '不得退回明文发请求');
  assert.equal(c1.notes.length, 1);
  assert.equal(c1.notes[0][1], '传输加密未配置密钥');
  assert.ok(c1.notes[0][2].includes('管理界面'), '通知应引导核对设置或重新安装订阅');

  // 1 小时内不重复弹出。
  now += 60 * 1000;
  const c2 = withClock(makeClient('surge', plain, store, { ...SIGN }), () => now);
  assertDoneOnce(await runScript(c2));
  assert.equal(c2.notes.length, 0);

  // 超过 1 小时再次提示。
  now += 60 * 60 * 1000;
  const c3 = withClock(makeClient('surge', plain, store, { ...SIGN }), () => now);
  assertDoneOnce(await runScript(c3));
  assert.equal(c3.notes.length, 1);
  assert.equal(c3.notes[0][1], '传输加密未配置密钥');
});

test('加密通道：ping 网络失败时立即中止，不发 rules/sync', async () => {
  const srv = {
    calls: [],
    handle(req) {
      this.calls.push(req);
      return { error: 'network unreachable' };
    },
  };
  const store = new Map([[scopedSealed('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: Date.now(), rules: RULES })]]);
  const c = makeClient('surge', srv, store, { ...SIGN }, sealedArgs());
  assertDoneOnce(await runScript(c));
  assert.equal(srv.calls.length, 1, 'ping 网络失败后应直接中止');
  assert.deepEqual(c.notes.map((n) => n[1]), ['加密连接失败']);
});

test('所有通知模式（always / changed / first）回传失败均限频弹出可见通知', async () => {
  for (const mode of ['always', 'changed', 'first']) {
    let now = 1700000000000;
    const customRules = {
      sources: [{ ...RULES.sources[0], notify: mode }],
    };
    const store = new Map([[scopedPlain('rules'), JSON.stringify({ etag: '"e1"', fetchedAt: now, rules: customRules })]]);
    const down = fakeServer({ down: true, rules: customRules });

    const c1 = withClock(makeClient('surge', down, store, { ...SIGN }), () => now);
    assertDoneOnce(await runScript(c1));
    assert.equal(c1.notes.length, 1, `${mode}: 首次失败必须通知`);
    assert.equal(c1.notes[0][1], '回传失败', mode);
    assert.ok(!c1.notes[0][2].includes('DEV-001'), `${mode}: 通知不能泄露字段值`);

    // 1 分钟后再次失败应限频。
    now += 60 * 1000;
    const c2 = withClock(makeClient('surge', down, store, { ...SIGN }), () => now);
    assertDoneOnce(await runScript(c2));
    assert.equal(c2.notes.length, 0, `${mode}: 限频窗口内不应刷屏`);

    // 恢复成功后再次失败应立即重新提示。
    now += 60 * 1000;
    const up = fakeServer({ rules: customRules });
    assertDoneOnce(await runScript(withClock(makeClient('surge', up, store, { ...SIGN }), () => now)));
    assert.equal(up.syncs().length, 1, mode);

    now += 120 * 1000;
    const changedSign = { ...SIGN, body: '{"deviceId":"DEV-002"}' };
    const c3 = withClock(makeClient('surge', down, store, changedSign), () => now);
    assertDoneOnce(await runScript(c3));
    assert.equal(c3.notes.length, 1, `${mode}: 成功后再次失败应恢复提示`);
    assert.equal(c3.notes[0][1], '回传失败', mode);
  }
});

test('主地址 502/503/504 触发备用地址 5 分钟熔断；备用失败时清除熔断回退主地址', async () => {
  const args = `base=${encodeURIComponent(BASE)}&fallback=${encodeURIComponent(FALLBACK)}&token=fs_tok`;
  for (const status of [502, 503, 504]) {
    let now = 1700000000000;
    let primaryState = status;
    let fallbackState = 200;
    const store = new Map();
    const server = fakeServer({
      onRequest(req) {
        if (req.url.startsWith(BASE) && primaryState !== 200) {
          return primaryState === 'err' ? { error: 'connection refused' } : { status: primaryState, headers: {}, body: 'bad gateway' };
        }
        if (req.url.startsWith(FALLBACK) && fallbackState !== 200) {
          return fallbackState === 'err' ? { error: 'fallback down' } : { status: fallbackState, headers: {}, body: 'unavailable' };
        }
        return null;
      },
    });

    // 第一次请求：rules 在主地址遇到 502/503/504，切到备用地址成功并写入 5 分钟熔断，紧接着 sync 直接走备用。
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, { ...SIGN }, args), () => now)));
    const firstPrimaryCalls = server.calls.filter((x) => x.url.startsWith(BASE)).length;
    const firstFallbackCalls = server.calls.filter((x) => x.url.startsWith(FALLBACK)).length;
    assert.equal(firstPrimaryCalls, 1, `HTTP ${status}: 仅首次探测主地址，后续 sync 走熔断备用`);
    assert.equal(firstFallbackCalls, 2, `HTTP ${status}: rules 与 sync 均由备用地址完成`);
    const fbUntil = Number(store.get(scopedPlain('fb_until')));
    assert.equal(fbUntil, now + 5 * 60 * 1000, `HTTP ${status}: 应记录 5 分钟熔断截止时间`);

    // 2 分钟后（熔断期内）再次变化回传：直接走备用地址，不请求主地址。
    now += 2 * 60 * 1000;
    const prevPrimaryCount = server.calls.filter((x) => x.url.startsWith(BASE)).length;
    const signNext = { ...SIGN, body: '{"deviceId":"DEV-002"}' };
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, signNext, args), () => now)));
    assert.equal(server.calls.filter((x) => x.url.startsWith(BASE)).length, prevPrimaryCount, `HTTP ${status}: 熔断期内不应阻塞在主地址`);

    // 熔断期内备用地址故障、主地址已恢复：应清除熔断并回退主地址成功。
    now += 60 * 1000;
    primaryState = 200;
    fallbackState = 503;
    const signBack = { ...SIGN, body: '{"deviceId":"DEV-003"}' };
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, signBack, args), () => now)));
    assert.equal(store.get(scopedPlain('fb_until')), '', `HTTP ${status}: 备用失败后应清除熔断`);
    assert.ok(server.syncs().at(-1).url.startsWith(BASE), `HTTP ${status}: 应回退到主地址成功`);

    // 再次进入熔断并等 5 分钟过期后，恢复优先尝试主地址。
    now += 60 * 1000;
    primaryState = 'err';
    fallbackState = 200;
    const signTrip = { ...SIGN, body: '{"deviceId":"DEV-004"}' };
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, signTrip, args), () => now)));
    assert.equal(Number(store.get(scopedPlain('fb_until'))), now + 5 * 60 * 1000);

    now += 5 * 60 * 1000 + 1;
    primaryState = 200;
    const signAfterExpire = { ...SIGN, body: '{"deviceId":"DEV-005"}' };
    assertDoneOnce(await runScript(withClock(makeClient('surge', server, store, signAfterExpire, args), () => now)));
    assert.ok(server.syncs().at(-1).url.startsWith(BASE), `HTTP ${status}: 熔断过期后应恢复走主地址`);
  }
});

test('scanJSON：大体积 JSON 线性扫描性能与 __proto__ 原型安全', () => {
  const f = load();

  // 原型污染防护：__proto__ 键不得污染 Object.prototype，且不暴露继承属性。
  const malicious = '{"__proto__":{"polluted":"yes"},"constructor":{"prototype":{"polluted":"yes"}},"safe":"ok"}';
  const reqProto = { method: 'POST', url: 'https://a.example.com/', headers: {}, body: malicious };
  assert.equal(f.extractField({ in: 'body_json', path: 'safe' }, reqProto), 'ok');
  assert.equal(f.extractField({ in: 'body_json', path: '__proto__.polluted' }, reqProto), 'yes');
  assert.equal(f.extractField({ in: 'body_json', path: 'toString' }, reqProto), undefined);
  assert.equal(({}).polluted, undefined, 'Object.prototype 不得被污染');
  assert.equal(Object.prototype.polluted, undefined, 'Object.prototype 不得被污染');

  // 大体积 JSON（约 350 KB、数千字段 + 转义字符 + 超大整数）：O(N) 游标扫描应迅速完成且取值精确。
  const items = [];
  for (let i = 0; i < 4000; i++) {
    items.push(`{"k":"val_\\"${i}\\"_padding_text_0123456789abcdef","n":${i},"ok":true,"nil":null}`);
  }
  const bigBody = `{"list":[${items.join(',')}],"tail":{"snowflake":9007199254740993123,"token":"final_tok"}}`;
  assert.ok(bigBody.length > 300 * 1024);
  const start = Date.now();
  const reqBig = { method: 'POST', url: 'https://a.example.com/', headers: {}, body: bigBody };
  assert.equal(f.extractField({ in: 'body_json', path: 'tail.snowflake' }, reqBig), '9007199254740993123');
  assert.equal(f.extractField({ in: 'body_json', path: 'tail.token' }, reqBig), 'final_tok');
  const elapsed = Date.now() - start;
  assert.ok(elapsed < 1000, `大体积 JSON 扫描耗时过长：${elapsed}ms`);
});
