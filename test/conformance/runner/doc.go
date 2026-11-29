// Package runner is the Telltale SDK conformance runner (fp task 1.6). It loads the captured fixtures in
// test/conformance/fixtures/<sdk>/<scenario>/ with their expect.yml (format: test/conformance/EXPECT_FORMAT.md),
// replays every request and checks the HTTP response, the per-item outcomes and the extracted records.
//
// Two modes share the loader, the replayer and the checks:
//
//   - Fixture mode (default, part of `go test ./test/conformance/...`): ingest runs in-process
//     (ingest.NewHandler) behind recording fakes of the Queue and OutcomeRecorder ports. No network
//     beyond the loopback test server, no database.
//   - Live mode (opt-in, TELLTALE_CONFORMANCE_LIVE=1): builds and starts a real telltale and runs the real
//     SDK scripts (test/conformance/python, test/conformance/js) against it through a recording proxy.
//
// This is a test tool. Production code never imports it.
package runner
