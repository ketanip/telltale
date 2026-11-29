// Package releases owns releases, environments, deploys, release health from session items (crash-free
// sessions and users) and the sentry-cli releases / deploys API (Phase 10, tasks 10.1-10.3).
//
// Pieces and how wire.go uses them:
//
//   - Service (New): release list and detail per project, environments (hide / show), deploys, release
//     health, and the writes sentry-cli makes. Every change writes an activity entry with its actor (D18).
//   - Service.Sessions() is the errortracker.UnitHandler for session and sessions work units
//     (WriterDeps.Sessions). It adds each batch to hourly rows per (project, release, environment):
//     counts per outcome and HyperLogLog sketches of distinct users (did) and crashed users.
//   - CLIHandler / MountCLI: the endpoints sentry-cli calls under /api/0/ (releases new, finalize,
//     set-commits (accepted, commits ignored), list, info, deploys new / list), Bearer token auth through
//     the Authenticator port.
//
// "Resolve in next release": whenever a release is associated with a project for the first time (an
// event, a session or sentry-cli), the NextRelease port (wire passes workflow.AssignNextRelease) runs in the
// same transaction before the association is written, so issues waiting for the project's next release
// get that release.
//
// Releases and environments are organisation-wide (schema spec 3.3) and never deleted in v1.
package releases
