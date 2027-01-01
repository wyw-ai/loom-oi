'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { spawn, execFileSync } = require('node:child_process');
const { once } = require('node:events');
const { createInterface } = require('node:readline');
const { createServer } = require('node:http');
const fs = require('node:fs/promises');
const path = require('node:path');
const os = require('node:os');
const { PNG } = require('pngjs');
const { actions, check, config, Fault, startupDiagnostic } = require('../worker/contract.cjs');
const {
  classifyLaunchError,
  runtimeFontConfig,
  runtimeLibraryPaths,
  requireIsolatedLinux,
} = require('../worker/contract.cjs');
const profileOwner = { access_identity: 'fixture', instance_ref: 'workbench' };
// Worker environment that loads the test-only driver recorder; the extra variables
// select its opt-in hooks.
const recorderPreload = path
  .join(__dirname, 'fixtures', 'launch-recorder.cjs')
  .replace(/\\/g, '/');
const recorderEnv = (extra) => ({
  NODE_OPTIONS:
    (process.env.NODE_OPTIONS ? process.env.NODE_OPTIONS + ' ' : '') +
    '--require "' +
    recorderPreload +
    '"',
  ...extra,
});
const recorded = async (file) =>
  fs
    .readFile(file, 'utf8')
    .then(
      (text) => text.trim().split('\n').filter(Boolean).map((line) => JSON.parse(line)),
      () => [],
    );
async function fixture(t, options = {}, beforeStart = async () => {}, extraEnv = {}) {
  const base = await fs.mkdtemp(path.join(os.tmpdir(), 'oi-browser-test-'));
  if (process.platform === 'win32') {
    const identity = JSON.parse(
      execFileSync('whoami.exe', ['/user', '/fo', 'csv', '/nh'], { encoding: 'utf8' })
        .trim()
        .split(',')
        .at(-1),
    );
    execFileSync(
      'icacls.exe',
      [
        base,
        '/inheritance:r',
        '/grant:r',
        '*' + identity + ':(OI)(CI)F',
        '*S-1-5-18:(OI)(CI)F',
        '*S-1-5-32-544:(OI)(CI)F',
      ],
      { stdio: 'ignore' },
    );
  }
  const state = path.join(base, 'state'),
    profile = path.join(base, 'profile');
  await fs.mkdir(state, { mode: 0o700 });
  await fs.mkdir(profile, { mode: 0o700 });
  await beforeStart(state);
  // Functions receive the ACL-restricted base, so a test can add its own profile
  // directories there before the worker validates the configuration, and derive
  // worker environment from those paths.
  const resolved = typeof options === 'function' ? await options(base) : options;
  const env = typeof extraEnv === 'function' ? await extraEnv(base) : extraEnv;
  const archive = process.env.OI_BROWSER_TEST_ROOT;
  const app = archive ? path.resolve(archive) : path.resolve(__dirname, '..');
  const executable = archive
    ? path.join(app, 'runtime', process.platform === 'win32' ? 'node.exe' : 'node')
    : process.execPath;
  const child = spawn(executable, [path.join(app, 'worker/main.cjs')], {
    stdio: ['pipe', 'pipe', 'pipe'],
    windowsHide: true,
    cwd: app,
    env: { ...process.env, OI_BROWSER_TEST_LAUNCH_TRACE: '1', ...env },
  });
  // Consume the operator log so a chatty worker never blocks on a full pipe.
  let stderr = '';
  child.stderr.setEncoding('utf8');
  child.stderr.on('data', (chunk) => (stderr += chunk));
  const lines = createInterface({ input: child.stdout });
  const handlers = new Map();
  let serial = 0;
  let readyResolve, readyReject;
  const ready = new Promise((res, rej) => {
    readyResolve = res;
    readyReject = rej;
  });
  const closed = once(child, 'exit');
  const calls = new Set();
  lines.on('line', (line) => {
    const f = JSON.parse(line);
    if (f.type === 'ready') {
      readyResolve(f);
      return;
    }
    const pair = handlers.get(f.call_id);
    if (!pair) return;
    handlers.delete(f.call_id);
    if (f.type === 'error') pair.reject(Object.assign(new Error(f.error.message), f.error));
    else {
      try {
        check(pair.action + '_output', f.result);
        pair.resolve(f);
      } catch (e) {
        pair.reject(e);
      }
    }
  });
  child.on('exit', () => {
    const err = Error('Worker exited.\n' + stderr);
    readyReject(err);
    for (const p of handlers.values()) p.reject(err);
  });
  function send(msg) {
    child.stdin.write(JSON.stringify(msg) + '\n');
  }
  t.after(async () => {
    child.stdin.end();
    let timer;
    try {
      await Promise.race([
        closed,
        new Promise((_, reject) => {
          timer = setTimeout(() => {
            child.kill();
            reject(Error('Worker did not exit.'));
          }, 10000);
        }),
      ]);
    } finally {
      clearTimeout(timer);
      await fs.rm(base, { recursive: true, force: true, maxRetries: 6, retryDelay: 200 });
    }
  });
  send({
    type: 'start',
    protocol: 1,
    result_formats: ['json', 'content.v1'],
    config: {
      // Use an alternate spelling of the same Windows path, even when TEMP has no 8.3 alias.
      state_dir:
        process.platform === 'win32'
          ? state.replace(/^[A-Z]:/i, (drive) => drive.toLowerCase())
          : state,
      profiles: [{ alias: 'reports', path: profile, allowed_callers: [profileOwner] }],
      ...resolved,
    },
  });
  const first = await ready;
  assert.equal(first.handlers.length, actions.length);
  assert.deepEqual(first.result_formats, ['json', 'content.v1']);
  function call(action, input, context = profileOwner) {
    if (process.env.OI_BROWSER_TEST_TRACE) console.error('fixture call', action);
    calls.add(action);
    const call_id = 't' + ++serial;
    const wait = new Promise((resolve, reject) =>
      handlers.set(call_id, { resolve, reject, action }),
    );
    send({ type: 'invoke', call_id, handler: action, input, context });
    const pending = wait.then((f) => {
      assert.equal(f.result_format, action === 'screenshot' ? 'content.v1' : undefined);
      return f.result;
    });
    pending.call_id = call_id;
    return pending;
  }
  function cancel(pending) {
    send({ type: 'cancel', call_id: pending.call_id });
  }
  return { call, cancel, calls, state, stderr: () => stderr };
}
test(
  'record admission, bounded DOM scans, stale focus and expired input preserve page state',
  { timeout: 30000 },
  async (t) => {
    let hits = 0;
    const local = createServer((req, res) => {
      if (req.url === '/hit') {
        hits++;
        res.end('ok');
        return;
      }
      res.setHeader('Content-Type', 'text/html');
      res.end(
        '<button disabled onclick="fetch(\'/hit\')">Slow</button><input aria-label="Name">' +
          '<script>const list=document.createDocumentFragment();' +
          'for(let i=0;i<30000;i++)list.append(document.createElement("i"));document.body.appendChild(list);' +
          'setTimeout(()=>document.querySelector("button").disabled=false,1800);</script>',
      );
    });
    await new Promise((r) => local.listen(0, '127.0.0.1', r));
    t.after(() => {
      local.closeAllConnections();
      return new Promise((r) => local.close(r));
    });
    const url = 'http://127.0.0.1:' + local.address().port;
    const { call } = await fixture(t, {
      limits: { max_operation_records_per_session: 1, operation_retention_ms: 1000 },
    });
    const made = await call('create_session', {}),
      session = { session_id: made.session_id },
      p = { ...session, tab_id: made.tab_id };
    const nav = await call('navigate', { ...p, url });
    await assert.rejects(call('open_tab', session), { code: 'CAPACITY_EXCEEDED' });
    assert.equal((await call('list_tabs', session)).tabs.length, 1);
    const snap = await call('snapshot', { ...p, max_nodes: 8, max_chars: 60 });
    assert.equal(snap.truncated, true);
    assert.ok(snap.truncation_reasons.some((r) => ['node_limit', 'timeout'].includes(r)));
    await new Promise((r) => setTimeout(r, 1050));
    await assert.rejects(call('press_key', { ...p, key: 'Enter', document_id: made.document_id }), {
      code: 'STALE_DOCUMENT',
    });
    await new Promise((r) => setTimeout(r, 1050));
    // A fresh document starts its disabled period again.
    const reload = await call('navigate', { ...p, url, mode: 'goto' });
    assert.notEqual(nav.document_id, reload.document_id);
    await new Promise((r) => setTimeout(r, 1050));
    await assert.rejects(
      call('click', {
        ...p,
        target: { kind: 'role', document_id: reload.document_id, role: 'button', name: 'Slow' },
        timeout_ms: 100,
      }),
      { code: 'TIMEOUT' },
    );
    await new Promise((r) => setTimeout(r, 1000));
    assert.equal(hits, 0, 'expired input must not arrive when the button becomes enabled');
    assert.equal((await call('list_tabs', session)).tabs.length, 0);
    await call('close_session', session);
  },
);
test('stdio enforces the registered contract and trusted caller', async (t) => {
  const { call, state } = await fixture(t);
  assert.equal(startupDiagnostic(new Fault('INVALID_CONFIG', 'private input')), 'INVALID_CONFIG');
  assert.equal(startupDiagnostic(new Error('private path')), 'protocol or initialization error');
  if (process.platform === 'win32') {
    const denied = path.join(state, 'private-name-not-for-logs');
    await fs.mkdir(denied);
    execFileSync('icacls.exe', [denied, '/grant', '*S-1-1-0:R'], { stdio: 'ignore' });
    assert.throws(
      () => config({ state_dir: denied }),
      (err) =>
        startupDiagnostic(err) ===
        'INVALID_CONFIG: Windows directory ACL grants access to an untrusted principal.',
    );
  }
  assert.deepEqual(await call('list_sessions', {}), { sessions: [] });
  await assert.rejects(
    call(
      'create_session',
      { profile: 'reports' },
      { access_identity: 'other', instance_ref: 'workbench' },
    ),
    { code: 'PROFILE_NOT_ALLOWED' },
  );
  await assert.rejects(
    call('screenshot', {
      session_id: 's',
      tab_id: 't',
      clip: { x: -1, y: 2, width: 8, height: 8 },
    }),
    { code: 'INVALID_ARGUMENT' },
  );
  await assert.rejects(
    call('navigate', { session_id: 's', tab_id: 't', mode: 'reload', url: 'https://example.test' }),
    { code: 'INVALID_ARGUMENT' },
  );
  await assert.rejects(call('list_sessions', {}, {}), { code: 'RESOURCE_NOT_FOUND' });
});
test('reclaims only marked temporary profiles after both recorded processes have exited', async (t) => {
  const { state } = await fixture(t, {}, async (dir) => {
    const gone = spawn(process.execPath, ['-e', ''], { stdio: 'ignore', windowsHide: true });
    const oldPid = gone.pid;
    await once(gone, 'exit');
    for (const [entry, pid] of [
      ['session-aaaaaa', oldPid],
      ['session-bbbbbb', process.pid],
      ['unmanaged', oldPid],
    ]) {
      const sub = path.join(dir, entry);
      await fs.mkdir(sub, { mode: 0o700 });
      await fs.writeFile(
        path.join(sub, '.oi-browser-owner.json'),
        JSON.stringify({ app: 'browser', directory: entry, worker_pid: pid, browser_pid: pid }),
      );
    }
  });
  assert.deepEqual((await fs.readdir(state)).sort(), ['session-bbbbbb', 'unmanaged']);
});
test(
  'private Chromium runs all 18 actions, isolates callers and resumes a confirm',
  { timeout: 120000 },
  async (t) => {
    const local = createServer((req, res) => {
      res.setHeader('Content-Type', 'text/html; charset=UTF-8');
      res.end(
        '<title>Controlled form</title><body style="height:2100px"><label>Name<input id="name"></label>' +
          '<label>Flag<input type="checkbox" id="flag"></label><label for="choice">Choice</label><select id="choice"><option value="a">A</option><option value="b">B</option></select>' +
          "<button onclick=\"if(confirm('Continue?'))document.querySelector('output').innerText=++window.count\">Submit</button>" +
          '<button onclick="this.replaceWith(this.cloneNode(true))">Replace</button><output></output><input type="file" aria-label="File">' +
          '<div style="position:absolute;top:80px;left:32px;width:64px;height:32px;background:rgb(12,34,56)"></div>' +
          '<script>window.count=0;localStorage.setItem("seen",String(1+Number(localStorage.getItem("seen")||0)));' +
          'document.body.insertAdjacentHTML("beforeend","<p>visits "+localStorage.getItem("seen")+"</p>");</script></body>',
      );
    });
    await new Promise((r) => local.listen(0, '127.0.0.1', r));
    t.after(() => {
      local.closeAllConnections();
      return new Promise((r) => local.close(r));
    });
    const url = 'http://127.0.0.1:' + local.address().port;
    const { call, calls, state } = await fixture(t, {
      viewport: { width: 800, height: 600, device_scale_factor: 2 },
      limits: { max_inflight_calls: 1 },
    });
    const initial = await call('create_session', { profile: 'reports' });
    const p = { session_id: initial.session_id, tab_id: initial.tab_id },
      s = { session_id: p.session_id };
    assert.equal(initial.persistent, true);
    await assert.rejects(call('create_session', { profile: 'reports' }), { code: 'PROFILE_BUSY' });
    await assert.rejects(call('list_tabs', s, { access_identity: 'other', instance_ref: 'workbench' }), {
      code: 'RESOURCE_NOT_FOUND',
    });
    assert.equal((await call('list_sessions', {})).sessions[0].session_id, p.session_id);
    const nav = await call('navigate', { ...p, url });
    assert.equal(nav.result.http_status, 200);
    const snap = await call('snapshot', p);
    assert.match(snap.text, /visits 1/);
    const find = (name) => {
      const e = snap.elements.find((e) => e.name === name);
      assert.ok(e, 'Missing ' + name);
      return { kind: 'ref', snapshot_id: snap.snapshot_id, ref: e.ref };
    };
    const label = (text) => ({ kind: 'label', document_id: snap.document_id, text });
    await call('fill', { ...p, target: label('Name'), text: 'Ada' });
    await call('press_key', { ...p, target: label('Name'), key: 'End' });
    await call('press_key', { ...p, document_id: snap.document_id, key: 'Home' });
    assert.equal(
      (await call('set_checked', { ...p, target: label('Flag'), checked: true })).result
        .actual_checked,
      true,
    );
    assert.equal(
      (await call('set_checked', { ...p, target: label('Flag'), checked: true })).status,
      'unchanged',
    );
    assert.deepEqual(
      (await call('select_option', { ...p, target: label('Choice'), values: ['b'] })).result
        .selected_values,
      ['b'],
    );
    await call('hover', { ...p, target: find('Submit') });
    await assert.rejects(call('click', { ...p, target: label('File') }), {
      code: 'UNSUPPORTED_TARGET',
    });
    const stale = find('Replace');
    await call('click', { ...p, target: stale });
    await assert.rejects(call('click', { ...p, target: stale }), { code: 'STALE_TARGET' });
    const click = await call('click', { ...p, target: find('Submit'), timeout_ms: 250 });
    assert.equal(click.status, 'pending');
    await assert.rejects(call('screenshot', p), { code: 'TAB_BUSY' });
    await new Promise((r) => setTimeout(r, 350));
    const listing = await call('list_tabs', { ...s, operation_id: click.operation_id });
    assert.equal(listing.operation.state, 'blocked');
    const dialog = listing.tabs[0].dialogs[0];
    await call('handle_dialog', { ...p, dialog_id: dialog.dialog_id, action: 'accept' });
    let original;
    for (let i = 0; i < 50; i++) {
      original = (await call('list_tabs', { ...s, operation_id: click.operation_id })).operation;
      if (original.state === 'completed') break;
      await new Promise((r) => setTimeout(r, 20));
    }
    assert.equal(original.state, 'completed');
    assert.equal(original.receipt.operation_id, click.operation_id);
    assert.equal(
      (await call('wait_for', { ...p, condition: { kind: 'text', text: '1' } })).status,
      'matched',
    );
    assert.equal(
      (
        await call('wait_for', {
          ...p,
          condition: { kind: 'text', text: 'never occurs' },
          timeout_ms: 150,
        })
      ).status,
      'timed_out',
    );
    const region = { x: 40, y: 84, width: 8, height: 8 },
      pic = await call('screenshot', { ...p, clip: region });
    const png = PNG.sync.read(Buffer.from(pic.content[1].data, 'base64'));
    assert.deepEqual([png.width, png.height, ...png.data.subarray(0, 4)], [8, 8, 12, 34, 56, 255]);
    assert.deepEqual(pic.structuredContent.source_rect, region);
    await assert.rejects(
      call('screenshot', { ...p, clip: { x: 799, y: 599, width: 2, height: 2 } }),
      { code: 'INVALID_ARGUMENT' },
    );
    assert.equal((await call('scroll', { ...p, delta_y: 200 })).result.changed, true);
    const tab = await call('open_tab', s);
    await call('close_tab', { ...s, tab_id: tab.tab_id });
    await call('close_session', s);
    assert.equal((await call('close_session', s)).status, 'already_closed');
    const reused = await call('create_session', { profile: 'reports' });
    const rp = { session_id: reused.session_id, tab_id: reused.tab_id };
    await call('navigate', { ...rp, url });
    assert.match((await call('snapshot', rp)).text, /visits 2/);
    await call('close_session', { session_id: rp.session_id });
    const tmp = await call('create_session', {});
    await call('close_session', { session_id: tmp.session_id });
    assert.deepEqual(await fs.readdir(state), []);
    assert.deepEqual(
      [...calls].sort(),
      actions.filter((action) => !action.endsWith('handoff')).sort(),
    );
  },
);
test('handoff transfers one session to a token holder and is revocable', { timeout: 30000 }, async (t) => {
  const operator = { access_identity: 'human-operator', instance_ref: 'operator-workbench' };
  const local = createServer((req, res) => {
    res.setHeader('Content-Type', 'text/html; charset=utf-8');
    res.end('<title>Handoff</title><h1>Handoff ready</h1>');
  });
  await new Promise((r) => local.listen(0, '127.0.0.1', r));
  t.after(() => {
    local.closeAllConnections();
    return new Promise((r) => local.close(r));
  });
  const url = 'http://127.0.0.1:' + local.address().port;
  const { call } = await fixture(t);
  const made = await call('create_session', { profile: 'reports' });
  const session = { session_id: made.session_id };
  const page = { ...session, tab_id: made.tab_id };
  // Handoff stages are observable as incremental events from the caller's cursor.
  const before = (await call('list_tabs', session)).events.cursor;
  const handoff = await call('create_handoff', {
    ...session,
    reason: 'Complete ordinary site verification',
    ttl_seconds: 60,
  });
  assert.equal(handoff.state, 'pending');
  assert.match(handoff.token, /^[A-Za-z0-9_-]{43}$/);
  const created = await call('list_tabs', { ...session, after_sequence: before });
  assert.deepEqual(
    created.events.items.map((e) => e.type),
    ['handoff_created'],
  );
  assert.equal(created.events.items[0].resource_id, handoff.handoff_id);
  assert.ok(created.events.cursor > before);
  assert.equal(created.events.cursor, created.events.items.at(-1).sequence);
  assert.ok(!JSON.stringify(created).includes(handoff.token));
  assert.equal(
    (await call('list_sessions', {})).sessions[0].handoff.handoff_id,
    handoff.handoff_id,
  );
  assert.doesNotMatch(JSON.stringify((await call('list_sessions', {})).sessions[0]), /token/);
  await assert.rejects(
    call('navigate', { ...page, url }, operator),
    { code: 'RESOURCE_NOT_FOUND' },
  );
  await assert.rejects(
    call('claim_handoff', { handoff_id: handoff.handoff_id, token: 'x'.repeat(43) }, operator),
    { code: 'HANDOFF_DENIED' },
  );
  await assert.rejects(
    call('claim_handoff', { handoff_id: handoff.handoff_id, token: handoff.token }),
    { code: 'HANDOFF_DENIED' },
  );
  const claimed = await call(
    'claim_handoff',
    { handoff_id: handoff.handoff_id, token: handoff.token },
    operator,
  );
  assert.equal(claimed.state, 'active');
  assert.equal(claimed.session_id, made.session_id);
  assert.equal(claimed.tabs.length, 1);
  const claimEvents = await call('list_tabs', { ...session, after_sequence: created.events.cursor });
  assert.deepEqual(
    claimEvents.events.items.map((e) => e.type),
    ['handoff_claimed'],
  );
  assert.equal(claimEvents.events.items[0].resource_id, handoff.handoff_id);
  assert.ok(claimEvents.events.cursor > created.events.cursor);
  await assert.rejects(
    call('navigate', { ...page, url }),
    { code: 'HANDOFF_ACTIVE' },
  );
  await call('navigate', { ...page, url }, operator);
  assert.match((await call('snapshot', page, operator)).text, /Handoff ready/);
  assert.equal(
    (await call('list_sessions', {}, operator)).sessions[0].session_id,
    made.session_id,
  );
  const beforeEnd = (await call('list_tabs', session)).events.cursor;
  const ended = await call('end_handoff', {
    session_id: made.session_id,
    handoff_id: handoff.handoff_id,
  });
  assert.equal(ended.status, 'ended');
  const endEvents = await call('list_tabs', { ...session, after_sequence: beforeEnd });
  assert.deepEqual(
    endEvents.events.items.map((e) => e.type),
    ['handoff_ended'],
  );
  assert.equal(endEvents.events.items[0].resource_id, handoff.handoff_id);
  assert.ok(endEvents.events.cursor > beforeEnd);
  // Events name the handoff but never carry its one-time token.
  assert.ok(!JSON.stringify([created, claimEvents, endEvents]).includes(handoff.token));
  await assert.rejects(
    call('snapshot', page, operator),
    { code: 'RESOURCE_NOT_FOUND' },
  );
  await assert.rejects(
    call('claim_handoff', { handoff_id: handoff.handoff_id, token: handoff.token }, operator),
    { code: 'HANDOFF_NOT_FOUND' },
  );
  await call('close_session', session);
});
test('an expired handoff grants no access and releases the owner', { timeout: 30000 }, async (t) => {
  const operator = { access_identity: 'late-operator', instance_ref: 'operator-workbench' };
  const local = createServer((req, res) => {
    res.setHeader('Content-Type', 'text/html; charset=utf-8');
    res.end('<title>Recovered</title>');
  });
  await new Promise((r) => local.listen(0, '127.0.0.1', r));
  t.after(() => {
    local.closeAllConnections();
    return new Promise((r) => local.close(r));
  });
  const url = 'http://127.0.0.1:' + local.address().port;
  const { call } = await fixture(t);
  const made = await call('create_session', {});
  const session = { session_id: made.session_id };
  const before = (await call('list_tabs', session)).events.cursor;
  const handoff = await call('create_handoff', {
    session_id: made.session_id,
    reason: 'Short-lived verification',
    ttl_seconds: 1,
  });
  await new Promise((r) => setTimeout(r, 1200));
  await assert.rejects(
    call('claim_handoff', { handoff_id: handoff.handoff_id, token: handoff.token }, operator),
    { code: 'HANDOFF_NOT_FOUND' },
  );
  await assert.rejects(
    call('snapshot', { session_id: made.session_id, tab_id: made.tab_id }, operator),
    { code: 'RESOURCE_NOT_FOUND' },
  );
  // The rejected claim ran the expiry sweep, which released the owner and recorded it.
  const expired = await call('list_tabs', { ...session, after_sequence: before });
  assert.deepEqual(
    expired.events.items.map((e) => e.type),
    ['handoff_created', 'handoff_expired'],
  );
  assert.ok(expired.events.items.every((e) => e.resource_id === handoff.handoff_id));
  assert.ok(expired.events.cursor > before);
  assert.ok(!JSON.stringify(expired).includes(handoff.token));
  const listed = await call('list_sessions', {});
  assert.equal(listed.sessions[0].handoff, undefined);
  const activeBefore = expired.events.cursor;
  const active = await call('create_handoff', {
    session_id: made.session_id,
    reason: 'Claim before expiry',
    ttl_seconds: 1,
  });
  const claimed = await call(
    'claim_handoff',
    { handoff_id: active.handoff_id, token: active.token },
    operator,
  );
  assert.equal(claimed.state, 'active');
  await new Promise((r) => setTimeout(r, 1200));
  const page = { session_id: made.session_id, tab_id: made.tab_id };
  const navigated = await call('navigate', { ...page, url });
  assert.equal(navigated.result.http_status, 200);
  await assert.rejects(call('snapshot', page, operator), { code: 'RESOURCE_NOT_FOUND' });
  assert.equal((await call('list_sessions', {})).sessions[0].handoff, undefined);
  const activeEvents = await call('list_tabs', { ...session, after_sequence: activeBefore });
  assert.deepEqual(
    activeEvents.events.items.map((e) => e.type).filter((type) => type.startsWith('handoff_')),
    ['handoff_created', 'handoff_claimed', 'handoff_expired'],
  );
  assert.ok(activeEvents.events.cursor > activeBefore);
  assert.ok(!JSON.stringify(activeEvents).includes(active.token));
  await call('close_session', { session_id: made.session_id });
});

test('a handoff cannot be claimed after its session starts closing', { timeout: 30000 }, async (t) => {
  const operator = { access_identity: 'late-operator', instance_ref: 'operator-workbench' };
  const { call } = await fixture(t);
  const made = await call('create_session', {});
  const handoff = await call('create_handoff', {
    session_id: made.session_id,
    reason: 'Complete ordinary site verification',
    ttl_seconds: 60,
  });
  const closing = call('close_session', { session_id: made.session_id });
  await assert.rejects(
    call('claim_handoff', { handoff_id: handoff.handoff_id, token: handoff.token }, operator),
    { code: 'HANDOFF_NOT_FOUND' },
  );
  await closing;
});
test(
  'one CSS viewport chooses original PNG, original JPEG or a resized overview under the frame cap',
  { timeout: 90000 },
  async (t) => {
    const local = createServer((req, res) => {
      res.setHeader('Content-Type', 'text/html; charset=utf-8');
      const filled = Number(new URL(req.url, 'http://fixture.test').searchParams.get('pixels'));
      res.end(
        '<style>*{margin:0;padding:0}</style><canvas width="1280" height="720"></canvas><script>' +
          'const ctx=document.querySelector("canvas").getContext("2d"),img=ctx.createImageData(1280,720);' +
          'let seed=0x32577631;for(let i=0;i<img.data.length/4;i++){seed^=seed<<13;seed^=seed>>>17;seed^=seed<<5;' +
          'img.data[i*4]=i<' +
          filled +
          '?seed&255:255;img.data[i*4+1]=i<' +
          filled +
          '?(seed>>>8)&255:255;' +
          'img.data[i*4+2]=i<' +
          filled +
          '?(seed>>>16)&255:255;img.data[i*4+3]=255}ctx.putImageData(img,0,0);</script>',
      );
    });
    await new Promise((r) => local.listen(0, '127.0.0.1', r));
    t.after(() => {
      local.closeAllConnections();
      return new Promise((r) => local.close(r));
    });
    const { call } = await fixture(t);
    const made = await call('create_session', {}),
      p = { session_id: made.session_id, tab_id: made.tab_id };
    const url = 'http://127.0.0.1:' + local.address().port;
    for (const [pixels, mime, resized] of [
      [145000, 'image/png', false],
      [340000, 'image/jpeg', false],
      [921600, 'image/jpeg', true],
    ]) {
      await call('navigate', { ...p, url: url + '/?pixels=' + pixels, wait_until: 'load' });
      const shot = await call('screenshot', p),
        meta = shot.structuredContent;
      assert.equal(meta.mime_type, mime);
      assert.equal(meta.resized, resized);
      const bytes = Buffer.from(shot.content[1].data, 'base64');
      assert.equal(bytes.length, meta.encoded_bytes);
      const decoded =
        mime === 'image/png' ? PNG.sync.read(bytes) : require('jpeg-js').decode(bytes);
      assert.deepEqual([decoded.width, decoded.height], [meta.preview_width, meta.preview_height]);
      if (pixels === 145000) assert.ok(bytes.length > 384 * 1024);
      if (!resized) assert.equal(meta.preview_width, 1280);
      else assert.ok(meta.preview_width >= 768 && meta.preview_width < 1280);
    }
    await assert.rejects(
      call('screenshot', { ...p, clip: { x: 0, y: 0, width: 1280, height: 720 } }),
      { code: 'IMAGE_PREVIEW_TOO_LARGE' },
    );
    await call('close_session', { session_id: p.session_id });
  },
);
test(
  'three sessions close together without a capacity rejection and leave no session behind',
  { timeout: 120000 },
  async (t) => {
    const { call } = await fixture(t, { limits: { max_inflight_calls: 8, max_sessions: 8 } });
    // Sessions are opened one by one so this test isolates closing from launch
    // serialisation. Three scope profiles finish together in production.
    const created = [];
    for (let index = 0; index < 3; index += 1)
      created.push(
        await call('create_session', { timeout_ms: 20000, ...(index === 0 ? { profile: 'reports' } : {}) }),
      );
    assert.equal(new Set(created.map((c) => c.session_id)).size, 3);
    // Before the fix the third close was rejected with CAPACITY_EXCEEDED ("Control
    // capacity reached") and that session stayed open with its profile lock held.
    const closed = await Promise.all(
      created.map((c) => call('close_session', { session_id: c.session_id })),
    );
    assert.deepEqual(
      closed.map((c) => c.status),
      ['closed', 'closed', 'closed'],
    );
    assert.deepEqual((await call('list_sessions', {})).sessions, []);
    // The persistent profile lock was released by the concurrent close.
    assert.equal((await call('create_session', { profile: 'reports' })).state, 'ready');
  },
);
test(
  'a close that leaves the browser connected keeps the session and its profile for a retry',
  { timeout: 120000 },
  async (t) => {
    let eventLog;
    const { call, stderr } = await fixture(
      t,
      {},
      async () => {},
      (base) => {
        eventLog = path.join(base, 'events.jsonl');
        return recorderEnv({
          OI_TEST_EVENT_LOG: eventLog,
          OI_TEST_FAIL_CLOSE_ONCE_DIR: path.join(base, 'profile'),
        });
      },
    );
    const made = await call('create_session', { profile: 'reports' });
    // The driver throws before closing anything and the browser stays connected.
    await assert.rejects(call('close_session', { session_id: made.session_id }));
    const kept = (await call('list_sessions', {})).sessions;
    assert.equal(kept.length, 1);
    assert.equal(kept[0].state, 'closing');
    // The live browser still owns the profile, so the next caller is told it is busy.
    await assert.rejects(call('create_session', { profile: 'reports' }), { code: 'PROFILE_BUSY' });
    assert.match(stderr(), /still connected \(attempt 1, retry scheduled\)/);
    // An explicit retry reaches the driver's real close; only then does the session
    // retire and release the profile.
    const closed = await call('close_session', { session_id: made.session_id });
    assert.equal(closed.status, 'closed');
    assert.deepEqual((await call('list_sessions', {})).sessions, []);
    assert.equal((await call('create_session', { profile: 'reports' })).state, 'ready');
    const closes = (await recorded(eventLog)).filter((e) => e.event === 'close');
    assert.deepEqual(
      closes.map((e) => [e.ok, e.connected]),
      [
        [false, true],
        [true, false],
      ],
    );
  },
);
test(
  'a temporary directory left behind after the browser closed is released and cleaned up later',
  { timeout: 120000 },
  async (t) => {
    let eventLog;
    const { call, state, stderr } = await fixture(
      t,
      {},
      async () => {},
      (base) => {
        eventLog = path.join(base, 'events.jsonl');
        return recorderEnv({
          OI_TEST_EVENT_LOG: eventLog,
          OI_TEST_FAIL_RM_ONCE_UNDER: path.join(base, 'state'),
        });
      },
    );
    const sessionDirs = async () =>
      (await fs.readdir(state)).filter((name) => name.startsWith('session-'));
    const made = await call('create_session', {});
    assert.equal((await sessionDirs()).length, 1);
    const closed = await call('close_session', { session_id: made.session_id });
    assert.equal(closed.status, 'closed');
    // The browser is gone, so the session and its slot are released at once; only
    // the directory waits for the maintenance timer.
    assert.deepEqual((await call('list_sessions', {})).sessions, []);
    assert.match(stderr(), /temporary directory cleanup deferred/);
    assert.equal((await sessionDirs()).length, 1);
    const deadline = Date.now() + 8000;
    while (Date.now() < deadline && (await sessionDirs()).length)
      await new Promise((r) => setTimeout(r, 250));
    assert.deepEqual(await sessionDirs(), []);
    assert.equal((await recorded(eventLog)).filter((e) => e.event === 'rm-fail').length, 1);
  },
);
test('launch failures classify into actionable codes without driver text', () => {
  const missing = classifyLaunchError(
    new Error(
      'browserType.launchPersistentContext: Target page, context or browser has been closed\n' +
        '[pid=1][err] /opt/pkg/chrome: error while loading shared libraries: libdbus-1.so.3: cannot open shared object file\n' +
        '--user-data-dir=/private/profile',
    ),
  );
  assert.equal(missing.code, 'BROWSER_RUNTIME_MISSING');
  assert.match(missing.message, /libdbus-1\.so\.3/);
  assert.doesNotMatch(missing.message, /\/opt\/pkg|\/private/);
  const sandbox = classifyLaunchError(
    new Error('Chromium sandboxing failed!\nNo usable sandbox! If you are running on Ubuntu 23.10+'),
  );
  assert.equal(sandbox.code, 'BROWSER_SANDBOX_UNAVAILABLE');
  const executable = classifyLaunchError(
    new Error("browserType.launchPersistentContext: Executable doesn't exist at /x/chrome\n"),
  );
  assert.equal(executable.code, 'BROWSER_EXECUTABLE_MISSING');
  assert.doesNotMatch(executable.message, /\/x\//);
  assert.equal(classifyLaunchError(new Error('browserType.launchPersistentContext: Timeout 1ms')), null);
  assert.equal(classifyLaunchError('not an error'), null);
  assert.equal(
    startupDiagnostic(new Fault('BROWSER_RUNTIME_MISSING', 'Chromium cannot load the system library x.so')),
    'BROWSER_RUNTIME_MISSING: Chromium cannot load the system library x.so',
  );
});
test(
  'concurrent create_session calls start serially and none fails or times out while queued',
  { timeout: 120000 },
  async (t) => {
    const { call, stderr } = await fixture(t, { limits: { max_inflight_calls: 8, max_sessions: 8 } });
    // Three temporary sessions arrive together with a launch timeout that is tight for a
    // cold Chromium start: before the launch gate the second and third lost the race
    // ("Target page, context or browser has been closed") or timed out while waiting.
    const started = Date.now();
    const created = await Promise.all(
      [1, 2, 3].map(() => call('create_session', { timeout_ms: 15000 })),
    );
    assert.equal(created.length, 3);
    assert.equal(new Set(created.map((c) => c.session_id)).size, 3);
    for (const c of created) assert.equal(c.state, 'ready');
    assert.ok(Date.now() - started < 60000, 'burst start took too long');
    assert.doesNotMatch(stderr(), /create_session failed/);
    assert.doesNotMatch(stderr(), /retrying after a transient launch failure/);
    // The worker's launch trace proves the gate: every launch ends before the next begins.
    const events = [...stderr().matchAll(/launch (begin|end) (\d+)/g)].map((m) => [m[1], Number(m[2])]);
    assert.ok(events.length >= 6, 'launch trace missing');
    let open = 0,
      maxOpen = 0;
    for (const [kind] of events) {
      open += kind === 'begin' ? 1 : -1;
      assert.ok(open >= 0 && open <= 1, 'concurrent Chromium launches observed');
      maxOpen = Math.max(maxOpen, open);
    }
    assert.equal(maxOpen, 1);
    assert.equal(open, 0);
    // Control queries keep their two-slot budget by design; close the burst in pairs.
    for (const pair of [created.slice(0, 2), created.slice(2)])
      await Promise.all(pair.map((c) => call('close_session', { session_id: c.session_id })));
  },
);
test(
  'a queued launch keeps its own budget and a cancelled launch never reaches the driver',
  { timeout: 120000 },
  async (t) => {
    const dirs = {};
    let log;
    // The driver holds A's launch for 2.6 s on top of its own start, so B waits in the
    // gate longer than B's 2 s budget. B can only succeed if its budget begins when the
    // gate grants its start, and C, cancelled while queued, must never be started.
    const preload = path.join(__dirname, 'fixtures', 'launch-recorder.cjs').replace(/\\/g, '/');
    const { call, cancel, stderr } = await fixture(
      t,
      async (base) => {
        // Profiles live under the fixture's ACL-restricted base so the worker
        // accepts them on Windows as well.
        for (const alias of ['A', 'B', 'C']) {
          dirs[alias] = path.join(base, alias);
          await fs.mkdir(dirs[alias], { mode: 0o700 });
        }
        log = path.join(base, 'launches.jsonl');
        return {
          limits: { max_inflight_calls: 8, max_sessions: 8 },
          profiles: ['A', 'B', 'C'].map((alias) => ({
            alias,
            path: dirs[alias],
            allowed_callers: [profileOwner],
          })),
        };
      },
      async () => {},
      () => ({
        NODE_OPTIONS:
          (process.env.NODE_OPTIONS ? process.env.NODE_OPTIONS + ' ' : '') +
          '--require "' +
          preload +
          '"',
        OI_TEST_LAUNCH_LOG: log,
        OI_TEST_LAUNCH_DELAY_DIR: dirs.A,
        OI_TEST_LAUNCH_DELAY_MS: '2600',
      }),
    );
    const launched = async () =>
      (await fs.readFile(log, 'utf8'))
        .trim()
        .split('\n')
        .map((line) => path.basename(JSON.parse(line).dir));
    const startedAt = Date.now();
    const a = call('create_session', { profile: 'A', timeout_ms: 12000 });
    const b = call('create_session', { profile: 'B', timeout_ms: 2000 });
    const c = call('create_session', { profile: 'C', timeout_ms: 12000 });
    await new Promise((r) => setTimeout(r, 50));
    cancel(c);
    await assert.rejects(c, { code: 'CANCELLED' });
    const [madeA, madeB] = await Promise.all([a, b]);
    assert.equal(madeA.state, 'ready');
    assert.equal(madeB.state, 'ready');
    assert.ok(Date.now() - startedAt > 2600, "A's hold did not precede B's start");
    // Let the gate drain the skipped launch before reading the driver's record.
    await new Promise((r) => setTimeout(r, 500));
    const profiles = await launched();
    assert.ok(profiles.includes('A') && profiles.includes('B'));
    assert.ok(profiles.indexOf('A') < profiles.indexOf('B'), 'launches left the gate out of order');
    assert.ok(!profiles.includes('C'), 'a cancelled queued launch reached the driver');
    assert.doesNotMatch(stderr(), /create_session failed/);
    // The cancelled session released C's profile, so the profile is usable again.
    const again = await call('create_session', { profile: 'C', timeout_ms: 12000 });
    assert.equal(again.state, 'ready');
    for (const made of [madeA, madeB, again])
      await call('close_session', { session_id: made.session_id });
    assert.equal((await launched()).filter((name) => name === 'C').length, 1);
  },
);
test('runtime layers follow the rootfs layout for the current platform only', async (t) => {
  const base = await fs.mkdtemp(path.join(os.tmpdir(), 'oi-browser-libs-'));
  t.after(() => fs.rm(base, { recursive: true, force: true }));
  assert.deepEqual(runtimeLibraryPaths(base), []);
  assert.equal(runtimeFontConfig(base), null);
  const triple = (process.arch === 'arm64' ? 'aarch64' : 'x86_64') + '-linux-gnu';
  await fs.mkdir(path.join(base, 'runtime-libs', 'lib', triple), { recursive: true });
  await fs.mkdir(path.join(base, 'runtime-libs', 'usr', 'lib', triple), { recursive: true });
  await fs.mkdir(path.join(base, 'runtime-libs', 'lib', 'powerpc64le-linux-gnu'), {
    recursive: true,
  });
  await fs.mkdir(path.join(base, 'runtime-libs', 'etc', 'fonts'), { recursive: true });
  await fs.writeFile(path.join(base, 'runtime-libs', 'etc', 'fonts', 'fonts.conf'), '<fontconfig/>\n');
  const paths = runtimeLibraryPaths(base);
  if (process.platform === 'linux') {
    assert.equal(paths.length, 2);
    assert.ok(paths.every((p) => p.endsWith(triple) && !p.includes('powerpc')));
    assert.equal(runtimeFontConfig(base), path.join(base, 'runtime-libs', 'etc', 'fonts', 'fonts.conf'));
  } else assert.deepEqual(paths, []);
  await fs.rm(path.join(base, 'runtime-libs', 'etc'), { recursive: true, force: true });
  assert.equal(runtimeFontConfig(base), null);
});
test('disabling the Chromium sandbox requires measured Linux isolation', () => {
  const isolated = {
    platform: 'linux',
    uid: 1000,
    status: 'NoNewPrivs:\t1\nCapEff:\t0000000000000000\n',
    rootfsReadOnly: true,
  };
  requireIsolatedLinux(isolated);
  assert.throws(
    () => requireIsolatedLinux({ ...isolated, platform: 'win32' }),
    /strong-isolation Linux/,
  );
  assert.throws(() => requireIsolatedLinux({ ...isolated, uid: 0 }), /non-root worker/);
  assert.throws(
    () => requireIsolatedLinux({ ...isolated, status: 'NoNewPrivs:\t0\nCapEff:\t0\n' }),
    /no-new-privileges/,
  );
  assert.throws(() => requireIsolatedLinux({ ...isolated, rootfsReadOnly: false }), /read-only/);
  assert.throws(
    () => requireIsolatedLinux({ ...isolated, status: 'NoNewPrivs:\t1\nCapEff:\t1\n' }),
    /dropped capabilities/,
  );
  assert.throws(() => requireIsolatedLinux({ ...isolated, status: null }), /no-new-privileges/);
});
async function eventually(read, pattern, ms = 5000) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const text = read();
    if (pattern.test(text)) return text;
    await new Promise((r) => setTimeout(r, 50));
  }
  assert.match(read(), pattern);
}
test(
  'readiness proves a Chromium launch and reports the effective sandbox policy',
  { timeout: 60000 },
  async (t) => {
    const { call, stderr } = await fixture(t);
    await eventually(stderr, /Browser worker ready: sandbox=on runtime_libs=\d+/);
    const made = await call('create_session', {});
    assert.equal(made.state, 'ready');
    await call('close_session', { session_id: made.session_id });
  },
);
