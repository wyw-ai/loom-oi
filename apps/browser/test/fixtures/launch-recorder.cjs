'use strict';
// Test-only preload for the worker process: records every persistent-context launch
// the worker asks the driver for, and can hold one profile's launch so that a
// queued launch with a shorter budget is observed. Selected through NODE_OPTIONS.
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
const log = process.env.OI_TEST_LAUNCH_LOG;
const delayDir = process.env.OI_TEST_LAUNCH_DELAY_DIR;
const delayMs = Number(process.env.OI_TEST_LAUNCH_DELAY_MS || 0);
// Real paths on both sides: the worker canonicalises configured directories
// (drive-letter casing, 8.3 aliases) and Windows names are case-insensitive.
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
const original = chromium.launchPersistentContext.bind(chromium);
chromium.launchPersistentContext = async (dir, options) => {
  if (log) fs.appendFileSync(log, JSON.stringify({ t: Date.now(), dir }) + '\n');
  if (delayDir && delayMs > 0 && same(dir, delayDir))
    await new Promise((resolve) => setTimeout(resolve, delayMs));
  return original(dir, options);
};
