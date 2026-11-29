// Package filters implements the ingest inbound filters (D15, spec section 9.1, task 3.6).
//
// A Filter runs at step 10 of the ingest pipeline on the normalised, unscrubbed event payload and answers
// "drop this event as filtered, and which filter said so". It is read-only: the payload is never modified.
//
// # Filters (names are the `filtered:<name>` outcome reasons)
//
//	browser_extensions  exception value or the crash-site frame comes from a browser extension
//	localhost           request.url host or user.ip_address is loopback
//	web_crawlers        request.headers User-Agent is a known crawler or monitoring bot
//	legacy_browsers     browser (contexts.browser, else the event's User-Agent, else the HTTP request's
//	                    User-Agent: spec Q18) is at or below a configured maximum version
//	error_messages      case-insensitive glob on "type: value" / value of each exception, and on the message
//	releases            case-insensitive glob on the event's release
//	discarded_hash      the grouping fingerprint hash is on the project's discard list (D15)
//
// # Configuration
//
// Each project stores a FilterConfig as JSON (projects.inbound_filters). The zero value filters nothing,
// DefaultConfig is what a new project should be created with. KeyInfo.FilterConfig may hold, in order of
// preference: a *Compiled (from Compile; fastest, build it once when the key cache is filled), a FilterConfig
// or *FilterConfig (compiled on every event: slow, tests only), or the raw JSON column as json.RawMessage,
// []byte or string (compiled once and cached by content). Anything unusable fails open (nothing filtered).
//
// # Discard by fingerprint hash
//
// Ingest does not know the grouping hash (spec 9.1): the grouper computes it downstream. FilterInput has no
// hash field, so the hash travels one of two ways:
//   - in errortracker, before storing: filters.DiscardsHash(cfg, hash), where cfg is the same
//     KeyInfo.FilterConfig value (preferred: this is where the spec runs it);
//   - or the coordinator puts it on the context with WithFingerprintHash before calling FilterEvent, and the
//     filter reports "discarded_hash".
//
// # Speed
//
// Everything is compiled once (glob patterns into literal/prefix/suffix/contains fast paths, browser rules into
// an array, hashes into a set). A check on a typical event with every filter on allocates nothing; see the
// benchmarks in filters_test.go.
package filters
