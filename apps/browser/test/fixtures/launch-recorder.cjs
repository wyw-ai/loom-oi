'use strict';
// Test-only preload for the worker process, selected through NODE_OPTIONS. Every
// hook is opt-in through the environment and inert otherwise:
//   OI_TEST_LAUNCH_LOG          JSONL of {t, dir} for each persistent-context launch
//   OI_TEST_LAUNCH_DELAY_DIR    hold this profile's launch for OI_TEST_LAUNCH_DELAY_MS
//   OI_TEST_FAIL_CLOSE_ONCE_DIR throw before the first close() of a context launched
//                               from this profile; every later close runs the original
//   OI_TEST_FAIL_RM_ONCE_UNDER  fail the first rm() of a session-* directory under
//                               this path; later removals run the original
//   OI_TEST_EVENT_LOG           JSONL of {t, event, ...} for the hooks above
const fs = require('node:fs');
const path = require('node:path');
// Loading the driver before the worker's entry point means its registry would
// otherwise resolve the default browser cache; point it at the bundled browsers
// exactly as the entry point does.
process.env.PLAYWRIGHT_BROWSERS_PATH ||= path.resolve(process.cwd(), 'browsers');
// The worker is either exercised from the source tree (dependencies beside it)
// or from an unpacked package (dependencies nested under worker/). Resolve the
// same copy the worker's runtime module loads so its export is patched.
const { chromium } = require(
  require.resolve('playwright-core', {
    paths: [path.join(process.cwd(), 'worker'), process.cwd()],
  })
);
const event = (record) => {
  if (!process.env.OI_TEST_EVENT_LOG) return;
  fs.appendFileSync(
    process.env.OI_TEST_EVENT_LOG,
    JSON.stringify({ t: Date.now(), ...record }) + '\n',
  );
};
// Real paths on both sides: the worker may hold an alternate spelling of the same
// directory (drive-letter case, short names) and Windows names are case-insensitive.
const real = (p) => {
  try {
    return fs.realpathSync.native(path.resolve(p));
  } catch {
    return path.resolve(p);
  }
};
const same = (a, b) => {
  if (!a || !b) return false;
  const left = real(a),
    right = real(b);
  return process.platform === 'win32'
    ? left.toLowerCase() === right.toLowerCase()
    : left === right;
};
const log = process.env.OI_TEST_LAUNCH_LOG;
const delayDir = process.env.OI_TEST_LAUNCH_DELAY_DIR;
const delayMs = Number(process.env.OI_TEST_LAUNCH_DELAY_MS || 0);
const failCloseDir = process.env.OI_TEST_FAIL_CLOSE_ONCE_DIR;
let closeFailed = false;
const original = chromium.launchPersistentContext.bind(chromium);
chromium.launchPersistentContext = async (dir, options) => {
  if (log) fs.appendFileSync(log, JSON.stringify({ t: Date.now(), dir }) + '\n');
  if (delayDir && delayMs > 0 && same(dir, delayDir))
    await new Promise((resolve) => setTimeout(resolve, delayMs));
  const context = await original(dir, options);
  if (failCloseDir && same(dir, failCloseDir)) {
    const close = context.close.bind(context);
    context.close = async (...args) => {
      const connected = () => !!context.browser()?.isConnected();
      if (!closeFailed) {
        closeFailed = true;
        event({ event: 'close', ok: false, connected: connected() });
        throw new Error('injected context close failure');
      }
      const result = await close(...args);
      event({ event: 'close', ok: true, connected: connected() });
      return result;
    };
  }
  return context;
};
const failRmUnder = process.env.OI_TEST_FAIL_RM_ONCE_UNDER;
if (failRmUnder) {
  const promises = require('node:fs/promises');
  const remove = promises.rm.bind(promises);
  let failed = false;
  promises.rm = async (target, options) => {
    const name = String(target);
    if (!failed && /^session-/.test(path.basename(name)) && same(path.dirname(name), failRmUnder)) {
      failed = true;
      event({ event: 'rm-fail', dir: name });
      throw Object.assign(new Error('injected directory removal failure'), { code: 'EBUSY' });
    }
    return remove(target, options);
  };
}
