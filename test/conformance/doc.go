// Package conformance holds the SDK conformance tests (fp task 1.6): fixture mode (fixture_test.go, default)
// and live mode (live_test.go, opt-in with TELLTALE_CONFORMANCE_LIVE=1). The shared loader, replayer and
// checks are in ./runner; the expectation format is EXPECT_FORMAT.md. This is a test tool, not product code.
package conformance
