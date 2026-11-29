// Small entry for the minified + debug-ID bundle (keeps the source map small).
import { init, captureException } from '@sentry/browser';

const params = new URLSearchParams(location.search);
const port = params.get('port');

init({
  dsn: `http://2a3b4c5d6e7f8091a2b3c4d5e6f708fb@127.0.0.1:${port}/1`,
  release: 'web-app@1.0.0',
  environment: 'production',
  integrations: (defaults) => defaults.filter((i) => ['GlobalHandlers', 'Dedupe', 'FunctionToString', 'InboundFilters'].includes(i.name)),
});

function chargeCard(amount) {
  throw new Error(`card declined for amount ${amount}`);
}

try { chargeCard(1999); } catch (e) { captureException(e); }
setTimeout(() => { document.title = 'done'; }, 500);
