// Package workflow is the issue workflow service of errortracker (fp tasks 4.3 and 4.5): resolve,
// unresolve, ignore, snooze, discard future events, merge, assign, comments, watch, delete, ownership
// rules and the snooze-expiry job.
//
// # Rules every method follows
//
//   - One db.Write per call (merge and delete: one per chunk of events, then one for the rest), with the
//     activity entry written by activity.Record in the same transaction as the change (D18). A call that
//     changes nothing (an issue already resolved the same way) writes no entry.
//   - The actor is passed in by the caller from the authenticated token or session, never from a request
//     body. Agents are accepted everywhere except where D16 forbids it: discard and delete return
//     ErrAgentForbidden for an agent actor; CanDiscard and CanDelete let a caller refuse earlier.
//   - Bulk methods change many issues in one transaction (all or nothing) and write one entry per issue.
//   - After a merge or delete the errortracker store's hash cache is invalidated (Deps.Cache), and after a
//     discard the projects resolver cache (Deps.Projects), both through small ports.
//
// # Snooze
//
// Snooze stores absolute targets in the columns the batch writer already reads: ignore_until (Unix ms),
// ignore_until_times_seen (times_seen now + N) and ignore_until_user_count (user_count now + N). The writer
// un-snoozes when new events reach a count target; ExpireSnoozes (run by Run on a ticker) handles the time
// target when no event arrives.
//
// # Ownership
//
// OwnershipAssigner is an eventbus subscriber on errortracker.TopicIssueCreated: it assigns a new issue to
// the first matching rule's user and writes an activity entry (actor system "ownership").
package workflow
