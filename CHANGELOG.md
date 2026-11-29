# Changelog

## v1.0.0

First public release.

- Sentry®-compatible ingest (`POST /api/{project_id}/envelope/`): errors, sessions, check-ins; unknown item types are accepted and dropped.
- Issues: grouping, regressions, search, assign, snooze, discard, merge, comments, ownership rules, retention.
- Alerts and notifications: email, Slack, webhook (HMAC-signed), Telegram; weekly digest.
- Monitors: cron check-ins, heartbeats, uptime, badges.
- Releases, deploys, release health, source maps (sentry-cli upload) and symbolication.
- Management API (OpenAPI 3.1), Restish CLI, remote MCP for AI agents with trust levels and approvals.
- Accounts with roles, two-factor sign-in, API and agent tokens, activity log.
- Continuous backups with Litestream, encrypted, with verify and restore.
- Data modes (none, gdpr, hipaa, strict) with scrubbing before storage.
