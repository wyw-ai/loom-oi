import {
  mkdtemp,
  rm,
  realpath,
  readdir,
  lstat,
  readFile,
  writeFile,
  rename,
} from 'node:fs/promises';
import { join, dirname, basename } from 'node:path';
import { createHash, randomBytes, randomUUID, timingSafeEqual } from 'node:crypto';
import { chromium } from 'playwright-core';
import type { BrowserContext } from 'playwright-core';
import {
  Config,
  Data,
  Fault,
  actions,
  abortable,
  assert,
  bound,
  check,
  classifyLaunchError,
  failure,
  timeout,
  wire,
} from './contract.cjs';
import { Session } from './state.cjs';
import { inputChecks, mutation } from './actions.cjs';
import { snapshot, waitFor } from './observe.cjs';
import { screenshot } from './image.cjs';

// A close that left the browser connected is retried on this cadence, at most this
// many times, before it needs an explicit close_session again.
const closeRetryLimit = 3;
const closeRetryEveryMs = 5000;
// A temporary directory that could not be removed after the browser closed is
// retried by the maintenance timer, at most this many times.
const cleanupRetryLimit = 5;
function connected(context: BrowserContext) {
  try {
    return !!context.browser()?.isConnected();
  } catch {
    return false;
  }
}

export class BrowserRuntime {
  private sessions = new Map<string, Session>();
  private removed = new Map<string, { owner: string; until: number }>();
  private temporary = new Map<string, string>();
  private locks = new Map<string, string>();
  private starting = new Map<string, Promise<void>>();
  private closing = new Map<string, Promise<string[]>>();
  // Temporary directories of retired sessions whose removal failed after the
  // browser closed. They no longer hold a session or a profile lock.
  private cleanup = new Map<string, { attempts: number }>();
  // Chromium starts are serialised: concurrent launchPersistentContext calls in one
  // worker race on the shared profile/state area and the loser dies with
  // "Target page, context or browser has been closed" before it ever becomes ready.
  private launchTail: Promise<unknown> = Promise.resolve();
  private launchQueued = 0;
  private ordinary = 0;
  private controls = 0;
  private dialogCalls = 0;
  private images = 0;
  private timer: NodeJS.Timeout;
  private reaping = false;
  private nextReap = 0;
  private nextCloseRetry = 0;
  readonly ready: Promise<void>;
  constructor(public cfg: Config) {
    this.timer = setInterval(() => {
      const time = Date.now();
      if (time >= this.nextReap) {
        this.nextReap = time + 30000;
        void this.reapOrphans().catch(() => {});
      }
      for (const [key, r] of this.removed) if (r.until <= time) this.removed.delete(key);
      this.expireDueHandoffs();
      for (const s of this.sessions.values()) {
        s.prune();
        if (s.active + cfg.limits.session_idle_timeout_ms <= time && s.closeAttempts === 0)
          void this.close(s).catch(() => {});
      }
      for (const [dir, task] of this.cleanup) {
        if (task.attempts >= cleanupRetryLimit) {
          this.cleanup.delete(dir);
          process.stderr.write(
            'Browser worker: temporary directory cleanup gave up: ' + basename(dir) + '\n',
          );
          continue;
        }
        task.attempts++;
        void this.removeTemporary(dir)
          .then(() => this.cleanup.delete(dir))
          .catch(() => {});
      }
      if (time >= this.nextCloseRetry) {
        this.nextCloseRetry = time + closeRetryEveryMs;
        for (const s of this.sessions.values())
          if (s.state === 'closing' && s.closeAttempts < closeRetryLimit)
            void this.close(s).catch(() => {});
      }
    }, 1000);
    this.timer.unref();
    // Readiness must prove the one capability this App exists for: Chromium
    // starts with the configured sandbox and the package's runtime libraries.
    this.ready = this.selfCheck().then(() => this.reapOrphans());
  }
  private launch<T>(job: () => Promise<T>): Promise<T> {
    // The caller's timeout covers only its own launch: the time spent queued behind
    // other launches is not charged against it, so a burst of create_session calls
    // with a short timeout cannot fail merely because they arrived together.
    this.launchQueued++;
    const run = this.launchTail.then(
      async () => {
        if (process.env.OI_BROWSER_TEST_LAUNCH_TRACE)
          process.stderr.write('Browser worker: launch begin ' + Date.now() + '\n');
        try {
          return await job();
        } finally {
          if (process.env.OI_BROWSER_TEST_LAUNCH_TRACE)
            process.stderr.write('Browser worker: launch end ' + Date.now() + '\n');
        }
      },
      job,
    );
    const tracked = run.finally(() => {
      this.launchQueued--;
    });
    this.launchTail = tracked.catch(() => {});
    return tracked;
  }
  private async selfCheck() {
    const dir = await mkdtemp(join(this.cfg.state_dir, 'selfcheck-'));
    try {
      const vp = this.cfg.viewport;
      const ctx = await this.launch(() =>
        chromium.launchPersistentContext(dir, {
          channel: 'chromium',
          chromiumSandbox: this.cfg.chromium_sandbox,
          headless: true,
          acceptDownloads: false,
          viewport: { width: vp.width, height: vp.height },
          deviceScaleFactor: vp.device_scale_factor,
          timeout: 10000,
          handleSIGINT: false,
          handleSIGTERM: false,
          handleSIGHUP: false,
        }),
      );
      await ctx.close();
    } catch (e) {
      const classified = classifyLaunchError(e);
      throw classified
        ? new Fault(classified.code, classified.message)
        : new Fault('BROWSER_START_FAILED', 'Chromium did not start during the worker self-check.');
    } finally {
      await rm(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 100 }).catch(
        () => {},
      );
    }
  }
  private async reapOrphans() {
    if (this.reaping) return;
    this.reaping = true;
    const dead = (pid: unknown) => {
      if (typeof pid !== 'number' || !Number.isSafeInteger(pid) || pid <= 0) return false;
      try {
        process.kill(pid, 0);
        return false;
      } catch (err) {
        return (err as NodeJS.ErrnoException).code === 'ESRCH';
      }
    };
    try {
      for (const entry of await readdir(this.cfg.state_dir, { withFileTypes: true })) {
        const selfCheck = /^selfcheck-[A-Za-z0-9]{6}$/.test(entry.name);
        if (!entry.isDirectory() || (!selfCheck && !/^session-[A-Za-z0-9]{6}$/.test(entry.name)))
          continue;
        const dir = join(this.cfg.state_dir, entry.name);
        try {
          if ((await realpath(dir)) !== dir) continue;
          // A worker that died mid self-check leaves an empty directory behind.
          if (selfCheck) {
            if (Date.now() - (await lstat(dir)).mtimeMs > 3600000)
              await rm(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 100 });
            continue;
          }
          const file = join(dir, '.oi-browser-owner.json'),
            stat = await lstat(file);
          if (!stat.isFile() || stat.size > 1024) continue;
          const marker = JSON.parse(await readFile(file, 'utf8'));
          if (
            marker.app !== 'browser' ||
            marker.directory !== entry.name ||
            !dead(marker.worker_pid) ||
            !dead(marker.browser_pid)
          )
            continue;
          await rm(dir, { recursive: true, force: true, maxRetries: 3, retryDelay: 100 });
        } catch {
          /* A live instance may have just removed or locked its directory. */
        }
      }
    } finally {
      this.reaping = false;
    }
  }
  async shutdown() {
    clearInterval(this.timer);
    await Promise.allSettled([...this.sessions.values()].map((s) => this.close(s)));
  }
  private async create(owner: string, context: Data, a: Data, ms: number, signal: AbortSignal) {
    assert(
      this.sessions.size < this.cfg.limits.max_sessions,
      'CAPACITY_EXCEEDED',
      'Session limit reached.',
    );
    assert(
      this.launchQueued < this.cfg.limits.max_sessions,
      'CAPACITY_EXCEEDED',
      'Session limit reached.',
    );
    const profile = this.cfg.profiles.find((p) => p.alias === a.profile);
    if (a.profile) {
      assert(
        profile?.allowed_callers.some(
          (p: Data) =>
            p.access_identity === context.access_identity && p.instance_ref === context.instance_ref,
        ),
        'PROFILE_NOT_ALLOWED',
        'The requested profile is unavailable.',
      );
      assert(!this.locks.has(profile!.path), 'PROFILE_BUSY', 'The profile is in use.');
    }
    const s = new Session(owner, a.profile ?? null, this.cfg);
    this.sessions.set(s.id, s);
    if (profile) this.locks.set(profile.path, s.id);
    let began: () => void = () => {};
    const begun = new Promise<void>((resolve) => (began = resolve));
    // Set when the launch gate grants this start. The caller's budget and the retry
    // budget are both measured from here, never from the time spent queued.
    let started = 0;
    const launch = async () => {
      const dir = profile?.path ?? (await mkdtemp(join(this.cfg.state_dir, 'session-')));
      if (!profile) this.temporary.set(s.id, dir);
      const vp = this.cfg.viewport;
      const ctx = await this.launch(async () => {
        // The gate grants the start here. A caller that already cancelled, or a
        // session that is closing or already failed while queued, must not start
        // Chromium; the slot passes to the next launch and this job releases it.
        if (signal.aborted || s.state === 'closing' || s.state === 'failed')
          throw new Fault('CANCELLED', 'Call cancelled.');
        started = Date.now();
        began();
        const attempt = (timeout: number) =>
          chromium.launchPersistentContext(dir, {
            channel: 'chromium',
            chromiumSandbox: this.cfg.chromium_sandbox,
            headless: true,
            acceptDownloads: false,
            viewport: { width: vp.width, height: vp.height },
            deviceScaleFactor: vp.device_scale_factor,
            timeout,
            handleSIGINT: false,
            handleSIGTERM: false,
            handleSIGHUP: false,
          });
        try {
          return await attempt(ms);
        } catch (e) {
          // A start that failed for a classified reason (runtime, sandbox, executable)
          // is deterministic; anything else may be a transient driver start failure,
          // which is retried once with the remaining budget.
          if (classifyLaunchError(e) || signal.aborted) throw e;
          const remaining = ms - (Date.now() - started);
          if (remaining < 1000) throw e;
          process.stderr.write(
            'Browser worker: create_session retrying after a transient launch failure\n',
          );
          return await attempt(remaining);
        }
      });
      s.context = ctx;
      if (!profile) {
        const cdp = await ctx.browser()!.newBrowserCDPSession();
        try {
          const info = await cdp.send('SystemInfo.getProcessInfo');
          const pid = info.processInfo.find((p) => p.type === 'browser')?.id;
          assert(pid, 'BROWSER_START_FAILED', 'Could not identify the managed browser process.');
          const mark = {
            app: 'browser',
            directory: basename(dir),
            worker_pid: process.pid,
            browser_pid: pid,
          };
          const file = join(dir, '.oi-browser-owner.json');
          await writeFile(file + '.new', JSON.stringify(mark), { flag: 'wx', mode: 0o600 });
          await rename(file + '.new', file);
        } finally {
          await cdp.detach().catch(() => {});
        }
      }
      ctx.on('close', () => {
        if (s.state !== 'closing') {
          s.state = 'interrupted';
          s.fault = { code: 'BROWSER_DISCONNECTED', message: 'Browser disconnected.' };
        }
      });
      ctx.on('page', (page) => {
        try {
          s.attach(page);
        } catch {
          void page.close({ runBeforeUnload: false }).catch(() => {});
        }
      });
      const page = ctx.pages()[0] ?? (await ctx.newPage());
      const tab = s.attach(page);
      await tab.initial;
      // Persistent profiles may remember pages. Only the new blank tab belongs to this session.
      if (page.url() !== 'about:blank') await page.goto('about:blank', { timeout: ms });
      for (const other of ctx.pages())
        if (other !== page) await other.close({ runBeforeUnload: false });
      await tab.sync();
      if (s.state === 'starting') s.state = 'ready';
    };
    const job = launch();
    this.starting.set(s.id, job);
    void job.finally(() => this.starting.delete(s.id)).catch(() => {});
    try {
      // Waiting for the gate responds to cancellation only: time spent queued behind
      // other launches is not charged against this caller. Once the gate grants the
      // start, the remaining budget is measured from that moment.
      await abortable(Promise.race([begun, job.then(() => undefined, () => undefined)]), signal);
      await timeout(job, started ? Math.max(1, ms - (Date.now() - started)) : ms, signal);
      assert(s.state === 'ready', 'BROWSER_START_FAILED', 'Browser did not become ready.');
      const t = [...s.tabs.values()][0];
      return {
        session_id: s.id,
        state: 'ready',
        profile: s.profile,
        persistent: !!s.profile,
        tab_id: t.id,
        document_id: t.document,
        viewport: this.cfg.viewport,
        capabilities: ['semantic_targets', 'snapshot_refs', 'frames', 'dialogs', 'screenshots'],
      };
    } catch (e) {
      const classified = classifyLaunchError(e);
      const err = classified
        ? new Fault(classified.code, classified.message)
        : failure(e, 'BROWSER_START_FAILED');
      // Operators read the worker log; callers only receive the classified code.
      const firstLine = String((e as Error)?.message ?? e).split('\n')[0].slice(0, 300);
      // A caller that cancelled its own launch is not a worker failure.
      if (err.code !== 'CANCELLED')
        process.stderr.write(
          'Browser worker: create_session failed: ' +
            err.code +
            (classified ? '' : ' ' + firstLine) +
            '\n',
        );
      s.fault = err.data();
      s.state = 'failed';
      void this.close(s).catch(() => {});
      throw new Fault(err.code, err.message, { session_id: s.id, state: 'failed' });
    }
  }
  private async removeTemporary(dir: string) {
    const real = await realpath(dir).catch((e: NodeJS.ErrnoException) => {
      if (e.code === 'ENOENT') return null;
      throw e;
    });
    if (real === null) return;
    assert(
      dirname(real) === this.cfg.state_dir && real === dir,
      'INTERNAL_ERROR',
      'Temporary directory changed identity.',
    );
    await rm(real, { recursive: true, force: true, maxRetries: 3, retryDelay: 100 });
  }
  private close(s: Session): Promise<string[]> {
    const other = this.closing.get(s.id);
    if (other) return other;
    const job = (async () => {
      s.state = 'closing';
      s.handoff = null;
      await this.starting.get(s.id)?.catch(() => {});
      const tabs = [...s.tabs.keys()];
      s.closeAttempts++;
      const context = s.context;
      if (context) {
        try {
          await context.close();
        } catch (e) {
          if (connected(context)) {
            // The browser is still up. The session stays with its profile lock so the
            // owner or the bounded timer retry can close it again: reporting it closed
            // would strand a live browser on a profile the next caller is told is free.
            s.fault = failure(e).data();
            process.stderr.write(
              'Browser worker: session close failed with the browser still connected (attempt ' +
                s.closeAttempts +
                (s.closeAttempts < closeRetryLimit ? ', retry scheduled' : ', explicit close only') +
                '): ' +
                String((e as Error)?.message ?? e).split('\n')[0].slice(0, 300) +
                '\n',
            );
            throw e;
          }
          // The driver reported an error but the browser is gone, so the profile is free.
          process.stderr.write(
            'Browser worker: session close reported an error with the browser disconnected; the session retires\n',
          );
        }
      }
      const dir = this.temporary.get(s.id);
      if (dir) {
        this.temporary.delete(s.id);
        try {
          await this.removeTemporary(dir);
        } catch (e) {
          // The browser is closed, so the session and its lock are released now; the
          // directory alone becomes a bounded cleanup task for the maintenance timer.
          this.cleanup.set(dir, { attempts: 0 });
          process.stderr.write(
            'Browser worker: temporary directory cleanup deferred: ' +
              String((e as Error)?.message ?? e).split('\n')[0].slice(0, 300) +
              '\n',
          );
        }
      }
      for (const [path, owner] of this.locks) if (owner === s.id) this.locks.delete(path);
      this.sessions.delete(s.id);
      this.removed.set(s.id, {
        owner: s.owner,
        until: Date.now() + this.cfg.limits.operation_retention_ms,
      });
      return tabs;
    })().catch((e) => {
      // Only a browser that is still connected gets here: the session is kept in its
      // closing state, so page mutations stay blocked and a later close can finish it.
      s.state = this.sessions.has(s.id) ? 'closing' : 'failed';
      s.fault ??= failure(e).data();
      throw e;
    });
    this.closing.set(s.id, job);
    void job.finally(() => this.closing.delete(s.id)).catch(() => {});
    return job;
  }
  private isHandoffOperator(s: Session | undefined, owner: string): boolean {
    return !!s?.handoff && s.handoff.state === 'active' && s.handoff.operator === owner &&
      s.handoff.expiresAt > Date.now();
  }
  private expireDueHandoffs() {
    const time = Date.now();
    for (const s of this.sessions.values())
      if (s.handoff && s.handoff.expiresAt <= time) this.expireHandoff(s);
  }
  private expireHandoff(s: Session) {
    if (!s.handoff || s.handoff.expiresAt > Date.now()) return;
    const handoffId = s.handoff.id;
    s.handoff = null;
    s.emit('handoff_expired', null, handoffId);
  }
  private createHandoff(owner: string, a: Data) {
    const s = this.sessions.get(a.session_id);
    assert(s && s.owner === owner, 'RESOURCE_NOT_FOUND', 'Resource is unavailable.');
    assert(s.state === 'ready', 'BROWSER_DISCONNECTED', 'Session is unavailable for handoff.');
    if (s.handoff) {
      if (s.handoff.expiresAt <= Date.now()) this.expireHandoff(s);
      else
        throw new Fault(
          'HANDOFF_BUSY',
          'The session already has an active or pending handoff.',
          { handoff_id: s.handoff.id, state: s.handoff.state },
        );
    }
    const handoffId = 'h_' + randomUUID();
    const token = randomBytes(32).toString('base64url');
    const ttl = Math.min(900, Math.max(1, Number(a.ttl_seconds ?? 300)));
    s.handoff = {
      id: handoffId,
      tokenHash: createHash('sha256').update(token).digest(),
      expiresAt: Date.now() + ttl * 1000,
      state: 'pending',
      operator: null,
      reason: bound(a.reason, 512),
    };
    s.active = Date.now();
    s.emit('handoff_created', null, handoffId);
    return {
      handoff_id: handoffId,
      session_id: s.id,
      state: 'pending',
      expires_at: new Date(s.handoff.expiresAt).toISOString(),
      profile: s.profile,
      persistent: !!s.profile,
      tab_count: s.tabs.size,
      token,
    };
  }
  private claimHandoff(owner: string, a: Data) {
    const s = [...this.sessions.values()].find((item) => item.handoff?.id === a.handoff_id);
    const handoff = s?.handoff;
    assert(
      s?.state === 'ready' && handoff && handoff.state === 'pending' &&
        handoff.expiresAt > Date.now(),
      'HANDOFF_NOT_FOUND',
      'The handoff is unavailable, expired, or already claimed.',
    );
    assert(owner !== s.owner, 'HANDOFF_DENIED', 'The handoff holder must differ from the session owner.');
    const supplied = createHash('sha256').update(String(a.token)).digest();
    assert(
      supplied.length === handoff.tokenHash.length &&
        timingSafeEqual(supplied, handoff.tokenHash),
      'HANDOFF_DENIED',
      'The handoff token is invalid.',
    );
    assert(
      handoff.expiresAt > Date.now(),
      'HANDOFF_NOT_FOUND',
      'The handoff is unavailable, expired, or already claimed.',
    );
    handoff.state = 'active';
    handoff.operator = owner;
    s.active = Date.now();
    s.emit('handoff_claimed', null, handoff.id);
    return {
      handoff_id: handoff.id,
      session_id: s.id,
      state: 'active',
      expires_at: new Date(handoff.expiresAt).toISOString(),
      profile: s.profile,
      persistent: !!s.profile,
      tabs: [...s.tabs.values()].map((t) => t.record()),
      events: s.events(),
    };
  }
  private endHandoff(owner: string, a: Data) {
    const s = this.sessions.get(a.session_id);
    const handoff = s?.handoff;
    assert(
      s && handoff && handoff.id === a.handoff_id &&
        (s.owner === owner || this.isHandoffOperator(s, owner)),
      'HANDOFF_NOT_FOUND',
      'The handoff is unavailable.',
    );
    s.handoff = null;
    s.active = Date.now();
    s.emit('handoff_ended', null, handoff.id);
    return { handoff_id: handoff.id, session_id: s.id, status: 'ended' };
  }
  async invoke(
    action: string,
    a: Data,
    context: Data,
    callId: string,
    signal: AbortSignal,
  ): Promise<Data> {
    assert(actions.includes(action), 'INVALID_ARGUMENT', 'Unknown handler.');
    check(action + '_input', a);
    inputChecks(action, a);
    assert(
      typeof context?.access_identity === 'string' &&
        !!context.access_identity &&
        typeof context?.instance_ref === 'string' &&
        !!context.instance_ref,
      'RESOURCE_NOT_FOUND',
      'Trusted caller identity is required.',
    );
    const owner = JSON.stringify([context.access_identity, context.instance_ref]);
    const cfg = this.cfg.limits,
      ms =
        action === 'create_session'
          ? Math.min(a.timeout_ms ?? 30000, 30000)
          : Math.min(a.timeout_ms ?? cfg.operation_timeout_ms, cfg.operation_timeout_ms);
    // Read-only control queries keep a two-slot budget. Closing is a lifecycle
    // operation and is never rejected for capacity: it is the only way an owner can
    // release a session and its profile lock, three profiles must be able to stop
    // together, and a rejected close strands the profile as PROFILE_BUSY. Closes of
    // one session coalesce; distinct concurrent closes are bounded by max_sessions.
    const control = ['list_sessions', 'list_tabs'].includes(action);
    const lifecycle = action === 'close_session' || action === 'close_tab';
    if (control) {
      assert(this.controls < 2, 'CAPACITY_EXCEEDED', 'Control capacity reached.');
      this.controls++;
    } else if (action === 'handle_dialog') {
      assert(this.dialogCalls < 2, 'CAPACITY_EXCEEDED', 'Dialog control capacity reached.');
      this.dialogCalls++;
    } else if (!lifecycle) {
      assert(this.ordinary < cfg.max_inflight_calls, 'CAPACITY_EXCEEDED', 'Call capacity reached.');
      this.ordinary++;
    }
    try {
      this.expireDueHandoffs();
      if (action === 'claim_handoff') return this.claimHandoff(owner, a);
      if (action === 'create_session') return await this.create(owner, context, a, ms, signal);
      if (action === 'list_sessions')
        return {
          sessions: [...this.sessions.values()]
            .filter((s) => s.owner === owner || this.isHandoffOperator(s, owner))
            .map((s) => s.record()),
        };
      if (action === 'close_session' && this.removed.get(a.session_id)?.owner === owner)
        return {
          session_id: a.session_id,
          status: 'already_closed',
          closed_tab_ids: [],
          warnings: [],
        };
      const s = this.sessions.get(a.session_id);
      const isOwner = s?.owner === owner;
      const isOperator = this.isHandoffOperator(s, owner);
      assert(s && (isOwner || isOperator), 'RESOURCE_NOT_FOUND', 'Resource is unavailable.');
      if (action === 'create_handoff') return this.createHandoff(owner, a);
      if (action === 'end_handoff') return this.endHandoff(owner, a);
      if (s.handoff?.state === 'active' && isOwner && !isOperator) {
        const readOnly = ['list_sessions', 'list_tabs', 'snapshot', 'screenshot', 'wait_for'];
        if (!readOnly.includes(action) && action !== 'close_session')
          throw new Fault(
            'HANDOFF_ACTIVE',
            'The session is controlled by an active handoff; end it before mutating the page.',
            { handoff_id: s.handoff.id },
          );
      }
      s.active = Date.now();
      s.prune();
      if (action === 'close_session')
        return {
          session_id: s.id,
          status: 'closed',
          closed_tab_ids: await timeout(this.close(s), ms, signal),
          warnings: [],
        };
      if (action === 'list_tabs') {
        const op = a.operation_id ? s.operations.get(a.operation_id) : null;
        assert(
          !a.operation_id || op,
          'OPERATION_RESULT_EXPIRED',
          'No retained result for that operation.',
        );
        const result: Data = {
          session_id: s.id,
          tabs: [...s.tabs.values()].map((t) => t.record()),
          events: s.events(a.after_sequence),
          operation: op?.data ?? null,
        };
        if (
          Buffer.byteLength(JSON.stringify(wire(callId, action, result))) + 1 >
          cfg.max_result_frame_bytes
        ) {
          for (const t of result.tabs) {
            t.url = null;
            t.title = null;
            t.frames = [];
            t.omitted_fields = ['url', 'title', 'frames'];
          }
        }
        return result;
      }
      if (action === 'close_tab' && s.closedTabs.has(a.tab_id))
        return { session_id: s.id, tab_id: a.tab_id, status: 'already_closed', warnings: [] };
      assert(
        s.state === 'ready' || action === 'close_tab',
        'BROWSER_DISCONNECTED',
        'Session is unavailable for browser actions.',
      );
      if (action === 'open_tab') {
        assert(
          s.tabs.size + s.openingTabs < cfg.max_tabs_per_session,
          'CAPACITY_EXCEEDED',
          'Tab limit reached.',
        );
        const ordinary = [...s.operations.values()].filter((op) => !op.control).length;
        assert(
          ordinary + s.openingTabs < cfg.max_operation_records_per_session,
          'CAPACITY_EXCEEDED',
          'Operation retention capacity reached.',
        );
        s.openingTabs++;
        let abandoned = false;
        const start = Date.now();
        const opening = (async () => {
          const page = await s.context!.newPage();
          try {
            const tab = s.attach(page);
            await tab.initial;
            assert(!abandoned, 'CANCELLED', 'Tab creation was cancelled.');
            return tab;
          } catch (e) {
            await page.close({ runBeforeUnload: false }).catch(() => {});
            throw e;
          }
        })();
        let tab;
        try {
          tab = await timeout(opening, ms, signal);
        } catch (e) {
          abandoned = true;
          void opening.finally(() => s.openingTabs--).catch(() => {});
          throw e;
        }
        // Registration runs synchronously until the first driver await, consuming our reserved slot.
        s.openingTabs--;
        return await mutation(tab, action, a, Math.max(1, ms - (Date.now() - start)), signal);
      }
      const t = s.tabs.get(a.tab_id);
      assert(t, 'RESOURCE_NOT_FOUND', 'Tab is unavailable.');
      if (action === 'close_tab') {
        await timeout(t.page.close({ runBeforeUnload: false }), ms, signal);
        return { session_id: s.id, tab_id: t.id, status: 'closed', warnings: [] };
      }
      if (action === 'wait_for') {
        const controller = new AbortController(),
          cursor = s.seq,
          start = Date.now();
        try {
          return await timeout(
            waitFor(t, a.condition, ms, AbortSignal.any([signal, controller.signal])),
            ms,
            signal,
          );
        } catch (e) {
          if (failure(e).code !== 'TIMEOUT') throw e;
          const blockers = [...t.dialogs.keys()].map((id) => ({ kind: 'dialog', id }));
          return {
            session_id: s.id,
            tab_id: t.id,
            document_id: t.document,
            status: blockers.length ? 'blocked' : 'timed_out',
            elapsed_ms: Date.now() - start,
            observation: null,
            events: s.events(cursor),
            pending: t.pending(),
            ...(blockers.length ? { blocked_by: blockers } : {}),
          };
        } finally {
          controller.abort();
        }
      }
      if (action === 'snapshot' || action === 'screenshot') {
        if (action === 'screenshot') {
          assert(this.images === 0, 'CAPACITY_EXCEEDED', 'Image processor is busy.');
          this.images++;
        }
        const controller = new AbortController();
        const combined = AbortSignal.any([signal, controller.signal]);
        const task =
          action === 'snapshot'
            ? snapshot(t, a, callId, combined)
            : screenshot(t, a, callId, ms, combined);
        try {
          return await timeout(task, ms, signal);
        } finally {
          controller.abort();
          if (action === 'screenshot') void task.finally(() => this.images--).catch(() => {});
        }
      }
      return await mutation(t, action, a, ms, signal);
    } finally {
      if (control) this.controls--;
      else if (action === 'handle_dialog') this.dialogCalls--;
      else if (!lifecycle) this.ordinary--;
    }
  }
}
