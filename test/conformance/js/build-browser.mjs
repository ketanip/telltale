// Builds the browser capture page into ./browser-dist:
//   app.js      unminified bundle (normal scenarios)
//   app.min.js  minified bundle with a debug ID injected + app.min.js.map (for source-map work)
// The debug ID is injected by @sentry/esbuild-plugin; no upload happens (no auth token, telemetry off).
import { build } from 'esbuild';
import { sentryEsbuildPlugin } from '@sentry/esbuild-plugin';
import { mkdirSync, copyFileSync, readFileSync, writeFileSync } from 'node:fs';

mkdirSync('browser-dist', { recursive: true });

await build({ entryPoints: ['browser/app.js'], bundle: true, format: 'esm', outfile: 'browser-dist/app.js', logLevel: 'warning' });

await build({
  entryPoints: ['browser/app-min.js'], bundle: true, format: 'esm', minify: true, sourcemap: true,
  outfile: 'browser-dist/app.min.js', logLevel: 'warning',
  plugins: [sentryEsbuildPlugin({
    telemetry: false,
    release: { name: 'web-app@1.0.0', create: false, finalize: false, deploy: undefined },
    sourcemaps: { assets: ['browser-dist/app.min.js', 'browser-dist/app.min.js.map'], filesToDeleteAfterUpload: undefined },
    errorHandler: (err) => { console.warn('sentry plugin (expected offline):', err.message); },
  })],
});

// The plugin injects the runtime snippet (with the debug ID) into the JS but only writes `debug_id`
// into the map during upload, which we skip. Do the rest of what `sentry-cli sourcemaps inject` does:
// add `debug_id` to the map and a `//# debugId=` comment to the bundle.
{
  const js = readFileSync('browser-dist/app.min.js', 'utf8');
  const m = js.match(/_sentryDebugIds\[[^\]]+\]="([0-9a-f-]{36})"/);
  if (!m) throw new Error('no debug ID found in app.min.js');
  const map = JSON.parse(readFileSync('browser-dist/app.min.js.map', 'utf8'));
  map.debug_id = m[1];
  map.debugId = m[1];
  // keep the map small: drop embedded sources of third-party SDK code, keep our own
  map.sourcesContent = map.sourcesContent.map((c, i) => (map.sources[i].includes('node_modules') ? null : c));
  writeFileSync('browser-dist/app.min.js.map', JSON.stringify(map));
  const withComment = js.replace(/\n?\/\/# sourceMappingURL=.*$/m, (x) => `\n//# debugId=${m[1]}${x}`);
  writeFileSync('browser-dist/app.min.js', withComment);
  console.log('debug ID', m[1]);
}

for (const [name, bundle] of [['index.html', 'app.js'], ['index.min.html', 'app.min.js']]) {
  writeFileSync(`browser-dist/${name}`, readFileSync('browser/index.html', 'utf8').replace('__BUNDLE__', bundle));
}
console.log('browser bundles built');
