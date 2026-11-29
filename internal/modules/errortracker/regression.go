package errortracker

// IsRegression decides whether new events re-open a resolved issue (schema spec section 6, step 5).
//
//   - resolution "now": any new event regresses.
//   - "in_release" / "in_next_release" with the release known (resolvedIn > 0): only an event in a
//     release created after it (a larger releases.id: releases are numbered in the order Telltale
//     first saw them, which is Sentry's default "newer by date" order), or an event without a release
//     (it cannot be proven old).
//   - "in_next_release" while the next release has not appeared yet (resolvedIn == 0): never; those
//     events belong to the release that is being replaced.
//   - "in_next_release" once the next release is known (workflow.AssignNextRelease set resolvedIn): an
//     event in that release or a newer one, or without a release. The fix was meant to ship in that
//     release, so an event from it means the fix did not work (Sentry behaves the same).
//
// newestRelease is the largest release id among the new events (0 = none had one); anyWithout reports
// whether some event had no release. Semver ordering, if wanted later, replaces this function.
func IsRegression(resolution string, resolvedIn, newestRelease int64, anyWithout bool) bool {
	switch resolution {
	case "in_release":
		if resolvedIn == 0 {
			return false
		}
		return anyWithout || newestRelease > resolvedIn
	case "in_next_release":
		if resolvedIn == 0 {
			return false
		}
		return anyWithout || newestRelease >= resolvedIn
	default:
		return true
	}
}

// Unsnooze reasons (IssueUnsnoozed.Reason and activity details).
const (
	UnsnoozeUntil     = "until"
	UnsnoozeTimesSeen = "times_seen"
	UnsnoozeUserCount = "user_count"
)

// SnoozeState is an ignored issue's snooze targets (absolute values; 0 = not set).
type SnoozeState struct {
	Until, TimesSeen, UserCount int64
}

// UnsnoozeReason reports which snooze condition the new totals meet ("" = none, stay ignored). An
// issue ignored without any condition stays ignored forever.
func UnsnoozeReason(s SnoozeState, nowMs, timesSeen, userCount int64) string {
	switch {
	case s.Until > 0 && nowMs >= s.Until:
		return UnsnoozeUntil
	case s.TimesSeen > 0 && timesSeen >= s.TimesSeen:
		return UnsnoozeTimesSeen
	case s.UserCount > 0 && userCount >= s.UserCount:
		return UnsnoozeUserCount
	}
	return ""
}
