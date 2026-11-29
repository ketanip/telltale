// Browser capture page. The scenario and capture-server port come from the query string.
import * as Sentry from '@sentry/browser';

const params = new URLSearchParams(location.search);
const port = params.get('port');
const scenario = params.get('scenario');

Sentry.init({
  dsn: `http://2a3b4c5d6e7f8091a2b3c4d5e6f708fb@127.0.0.1:${port}/1`,
  release: 'web-app@1.0.0',
  environment: 'production',
  integrations: scenario === 'transaction' ? [Sentry.browserTracingIntegration()] : [],
  tracesSampleRate: scenario === 'transaction' ? 1.0 : undefined,
  enableLogs: scenario === 'log',
  // A custom request header makes the request non-simple, so the browser sends a CORS preflight first.
  transportOptions: scenario === 'cors_preflight'
    ? { headers: { 'X-Sentry-Auth': 'Sentry sentry_version=7, sentry_key=2a3b4c5d6e7f8091a2b3c4d5e6f708fb' } }
    : undefined,
});

function chargeCard(amount) {
  throw new Error(`card declined for amount ${amount}`);
}

const scenarios = {
  // Uncaught error: goes through the global onerror handler.
  exception_uncaught() {
    Sentry.setTag('feature', 'checkout');
    setTimeout(() => chargeCard(1999), 0);
  },
  // Handled error captured explicitly, with tags/user/contexts/breadcrumbs.
  exception() {
    Sentry.setTag('feature', 'checkout');
    Sentry.setTag('region', 'eu-test');
    Sentry.setUser({ id: 'user-1001', email: 'jane.doe@example.com', ip_address: '203.0.113.7' });
    Sentry.setContext('order', { order_id: 'ord-42', total_cents: 1999 });
    Sentry.setExtra('cart_items', 3);
    Sentry.addBreadcrumb({ category: 'auth', message: 'user logged in', level: 'info' });
    Sentry.addBreadcrumb({ category: 'ui.click', message: 'button#pay', level: 'info' });
    try { chargeCard(1999); } catch (e) { Sentry.captureException(e); }
  },
  cors_preflight() {
    Sentry.captureMessage('cors preflight check', 'info');
  },
  message() {
    Sentry.captureMessage('disk usage above threshold', 'warning');
  },
  custom_fingerprint() {
    Sentry.withScope((scope) => {
      scope.setFingerprint(['payment-gateway', 'timeout']);
      Sentry.captureException(new Error('gateway timed out'));
    });
  },
  feedback() {
    Sentry.captureFeedback({ message: 'The pay button does nothing', email: 'jane.doe@example.com', name: 'Jane Doe' });
  },
  attachment() {
    Sentry.captureException(new Error('missing-key'), {
      attachments: [{ filename: 'notes.txt', data: 'made-up attachment contents\n', contentType: 'text/plain' }],
    });
  },
  log() {
    Sentry.logger.info('user signed in', { user: 'user-1001' });
    Sentry.logger.error('payment failed');
  },
  metric() {
    Sentry.metrics.count('checkout.completed', 1, { attributes: { plan: 'pro' } });
  },
  transaction() {
    // browserTracingIntegration sends the pageload span; add a custom one too.
    Sentry.startSpan({ name: 'checkout-flow', op: 'task' }, () => {});
  },
  sessions() {
    // The browser session integration starts a session at init; an error marks it errored.
    Sentry.captureMessage('session ok');
  },
  // Same as exception, but loaded from the minified bundle that carries a debug ID.
  exception_minified() {
    try { chargeCard(1999); } catch (e) { Sentry.captureException(e); }
  },
};

(async () => {
  scenarios[scenario]();
  await new Promise((r) => setTimeout(r, scenario === 'transaction' ? 1500 : 200));
  await Sentry.flush(5000);
  document.title = 'done';
})();
