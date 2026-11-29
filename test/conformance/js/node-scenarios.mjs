// Capture scenarios for @sentry/node. Run via: node node-scenarios.mjs <port> <scenario>
// Each scenario runs in its own process against the capture server.
import * as Sentry from '@sentry/node';

const PUBLIC_KEY = '1a2b3c4d5e6f70819293a4b5c6d7e8fa';
const RELEASE = 'node-app@1.0.0';

// Keep machine-specific data out of the fixtures (paths, hostname, hardware).
function scrub(event) {
  const cwd = process.cwd();
  for (const ex of event.exception?.values ?? []) {
    for (const f of ex.stacktrace?.frames ?? []) {
      for (const k of ['filename', 'abs_path']) {
        if (typeof f[k] === 'string') f[k] = f[k].replace(cwd, '/app').replace(/^file:\/\//, '');
      }
      delete f.pre_context; delete f.post_context; // source lines of local files
    }
  }
  for (const t of event.threads?.values ?? []) {
    for (const f of t.stacktrace?.frames ?? []) {
      if (typeof f.filename === 'string') f.filename = f.filename.replace(cwd, '/app');
      if (typeof f.abs_path === 'string') f.abs_path = f.abs_path.replace(cwd, '/app');
    }
  }
  if (event.contexts) {
    if (event.contexts.device) event.contexts.device = { boot_time: '2026-01-01T00:00:00.000Z', arch: 'arm64', memory_size: 17179869184, free_memory: 1073741824, processor_count: 8, cpu_description: 'Test CPU', processor_frequency: 3200 };
    if (event.contexts.os) event.contexts.os = { type: 'os', name: 'Linux', version: '6.1.0', kernel_version: '6.1.0-test' };
    if (event.contexts.cloud_resource) delete event.contexts.cloud_resource;
    if (event.contexts.app) event.contexts.app = { app_start_time: '2026-01-01T00:00:00.000Z', app_memory: 52428800 };
  }
  if (event.extra?.['sys.argv']) delete event.extra['sys.argv'];
  return event;
}

function init(port, opts = {}) {
  Sentry.init({
    dsn: `http://${PUBLIC_KEY}@127.0.0.1:${port}/1`,
    release: RELEASE,
    environment: 'production',
    serverName: 'conformance-host',
    beforeSend: scrub,
    beforeSendTransaction: scrub,
    ...opts,
  });
}

async function finish() {
  await Sentry.flush(5000);
  await Sentry.close(5000);
}

function chargeCard(amount) {
  throw new Error(`card declined for amount ${amount}`);
}

const scenarios = {
  async exception(port) {
    init(port);
    Sentry.setTag('feature', 'checkout');
    Sentry.setTag('region', 'eu-test');
    Sentry.setUser({ id: 'user-1001', email: 'jane.doe@example.com', ip_address: '203.0.113.7' });
    Sentry.setContext('order', { order_id: 'ord-42', total_cents: 1999 });
    Sentry.setExtra('cart_items', 3);
    Sentry.addBreadcrumb({ category: 'auth', message: 'user logged in', level: 'info' });
    Sentry.addBreadcrumb({ category: 'http', message: 'GET /cart', level: 'info', data: { status_code: 200 } });
    Sentry.addBreadcrumb({ category: 'ui.click', message: 'button#pay', level: 'info' });
    try { chargeCard(1999); } catch (e) { Sentry.captureException(e); }
    await finish();
  },
  async message(port) {
    init(port);
    Sentry.captureMessage('disk usage above threshold', 'warning');
    await finish();
  },
  async custom_fingerprint(port) {
    init(port);
    Sentry.withScope((scope) => {
      scope.setFingerprint(['payment-gateway', 'timeout']);
      Sentry.captureException(new Error('gateway timed out'));
    });
    await finish();
  },
  async cron_checkin(port) {
    init(port);
    const id = Sentry.captureCheckIn(
      { monitorSlug: 'nightly-report', status: 'in_progress' },
      { schedule: { type: 'crontab', value: '0 2 * * *' }, timezone: 'UTC', checkinMargin: 5, maxRuntime: 30, failureIssueThreshold: 2, recoveryThreshold: 1 },
    );
    Sentry.captureCheckIn({ checkInId: id, monitorSlug: 'nightly-report', status: 'ok', duration: 12.5 });
    await finish();
  },
  async cron_checkin_error(port) {
    init(port);
    const id = Sentry.captureCheckIn({ monitorSlug: 'nightly-report', status: 'in_progress' });
    Sentry.captureCheckIn({ checkInId: id, monitorSlug: 'nightly-report', status: 'error', duration: 3.0 });
    await finish();
  },
  async cron_with_monitor(port) {
    init(port);
    await Sentry.withMonitor('hourly-sync', async () => 'done',
      { schedule: { type: 'interval', value: 1, unit: 'hour' } });
    try {
      await Sentry.withMonitor('hourly-sync', async () => { throw new Error('sync failed'); });
    } catch { /* expected */ }
    await finish();
  },
  async sessions(port) {
    init(port);
    Sentry.startSession();
    Sentry.captureMessage('session ok');
    Sentry.endSession();
    await finish();
  },
  async sessions_crashed(port) {
    // An uncaught exception is the real "crashed" path: the SDK's onUncaughtException
    // integration captures it as handled=false, marks the session crashed, flushes and exits.
    init(port);
    Sentry.setUser({ id: 'user-2002' });
    Sentry.startSession();
    setTimeout(() => { throw new Error('fatal crash'); }, 10);
    await new Promise((r) => setTimeout(r, 5000));
  },
  async transaction(port) {
    init(port, { tracesSampleRate: 1.0 });
    await Sentry.startSpan({ name: 'checkout-flow', op: 'task' }, async () => {
      await Sentry.startSpan({ name: 'db query', op: 'db' }, async () => {});
    });
    await finish();
  },
  // Classic transaction item (traceLifecycle 'static'); the default lifecycle sends span v2 items.
  async transaction_static(port) {
    init(port, { tracesSampleRate: 1.0, traceLifecycle: 'static' });
    await Sentry.startSpan({ name: 'checkout-flow', op: 'task' }, async () => {
      await Sentry.startSpan({ name: 'db query', op: 'db' }, async () => {});
    });
    await finish();
  },
  async attachment(port) {
    init(port);
    Sentry.withScope((scope) => {
      scope.addAttachment({ filename: 'notes.txt', data: 'made-up attachment contents\n', contentType: 'text/plain' });
      Sentry.captureException(new Error('missing-key'));
    });
    await finish();
  },
  async feedback(port) {
    init(port);
    Sentry.captureFeedback({ message: 'The pay button does nothing', email: 'jane.doe@example.com', name: 'Jane Doe' });
    await finish();
  },
  async log(port) {
    init(port, { enableLogs: true });
    Sentry.logger.info('user signed in', { user: 'user-1001' });
    Sentry.logger.error('payment failed');
    await finish();
  },
  async metric(port) {
    init(port);
    Sentry.metrics.count('checkout.completed', 1, { attributes: { plan: 'pro' } });
    Sentry.metrics.distribution('checkout.duration', 123.4, { unit: 'millisecond' });
    await finish();
  },
  // The node transport only gzips bodies above 32 KiB, so "gzip" sends a large message
  // and "none" a small one.
  async compression_none(port) {
    init(port);
    Sentry.captureMessage('compression check', 'info');
    await finish();
  },
  async compression_gzip(port) {
    init(port);
    Sentry.captureMessage('compression check ' + 'abcdefghij'.repeat(8000), 'info');
    await finish();
  },
};

const [, , port, name] = process.argv;
if (name === '--list') { console.log(Object.keys(scenarios).join('\n')); process.exit(0); }
await fetch(`http://127.0.0.1:${port}/__scenario?sdk=node&name=${name}`, { method: 'POST' });
await scenarios[name](port);
