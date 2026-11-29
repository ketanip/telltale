// Package search is the issue search of fp task 4.4: a query language like Sentry's issue search, the
// Searcher port that runs it, keyset cursors, facets and status counts. The SQL lives in the per-engine
// adapters (CLAUDE.md rule 5); the SQLite one is errortracker/search/sqlitesearch, registered in
// Drivers under db.Engine.
//
// # Query language
//
// A query is a list of terms separated by spaces; all terms must match (AND).
//
//	TypeError "cannot read property"     free text: substring of title or culprit (quotes for phrases)
//	is:unresolved                        unresolved | resolved | ignored (alias archived) | regressed |
//	                                     snoozed | assigned | unassigned
//	assigned:me  assigned:42  assigned:none
//	level:error                          fatal | error | warning | info | debug
//	project:web-shop                     project slug
//	release:web-shop@1.4.2               the release tag
//	environment:production               the environment tag
//	browser.name:Chrome                  any other key is a tag
//	first-seen:-24h  last-seen:+7d       within the last 24 h / older than 7 days (units m, h, d, w)
//	first-seen:>2026-11-01               >, >=, <, <= with a date or an RFC 3339 time (UTC if no zone);
//	last-seen:2026-11-28                 a bare date is that whole day (UTC)
//	times-seen:>100  users:>=10          >, >=, <, <=, = (or none) with an integer, k and m suffixes
//	!key:value                           negation of any filter
//	key:[a,b,"c d"]                      OR within one key
//
// Keys also accept Sentry's spellings: firstSeen, lastSeen, timesSeen, assigned_to. Repeating a key ANDs
// the terms. A token whose key is not known and whose value is empty or starts with "//" (TypeError:,
// http://x) is free text; quote anything else that looks like key:value to search it as text.
//
// Free text of 3 or more characters uses the trigram FTS index (issues_fts); shorter text falls back to
// LIKE inside the rows the other filters select.
//
// Parse errors are *Error values with the rune position of the problem and what was expected; Run
// returns the same type for problems found against the data (unknown project, assigned:me without a
// viewer, a cursor from another query). errors.Is(err, ErrInvalidQuery) is true for all of them, so the
// API answers 400.
//
// Saved searches (later) store Query.String(), the canonical form, and parse it again when run;
// relative times stay relative.
package search
