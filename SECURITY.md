# Security policy

## Reporting a vulnerability

Please report security problems privately, not in a public issue.

Use GitHub private vulnerability reporting: open the **Security** tab of
[github.com/ketanip/telltale](https://github.com/ketanip/telltale), choose **Report a vulnerability**, and describe
the problem. Include the version (`telltale version`), the steps to reproduce it, and what an attacker could do with
it. Please do not include real customer data.

The maintainer will read your report, ask questions if needed, and work on a fix. This is an open-source project run
by volunteers, so response times can vary. Please give the maintainer a reasonable time to fix a problem
before you disclose it publicly.

## Supported versions

Only the latest release is supported. Security fixes land in a new release; older releases are not patched.
Upgrade with the steps in "Upgrading" in the [README](README.md).

## Security model in short

This is a summary of what Telltale does, not a promise that it is free of flaws. Review it against your own needs.

- **Sign-in and sessions.** Passwords are hashed with Argon2id. Sessions are stored on the server, use cookies that are
  HttpOnly and SameSite=Lax (and Secure on HTTPS), and have idle and absolute timeouts. Repeated failed sign-ins lock
  a username and a client IP for a while.
- **CSRF.** Requests that change state from a browser must come from the configured `url` (checked by `Origin`, else
  `Referer`).
- **Two-factor.** Optional TOTP for users, which can be required for everyone by setting or by data mode. Recovery
  codes are single use. Sensitive changes (tokens, roles, organisation settings) ask a user to re-authenticate.
- **Tokens.** API and agent tokens are random secrets shown once and stored only as hashes. They carry limited scopes
  and can be revoked. Agent tokens never get the admin scope and can never delete or discard anything. By default an
  agent's changes are proposals that a person approves.
- **IP allowlist.** `auth.ip_allowlist` can limit the UI and management API to chosen addresses. It does not apply to
  error ingestion, and `/metrics` is outside it, so restrict that endpoint at your reverse proxy.
- **Scrubbing.** Optional scrubbing removes secrets and personal data from events before they are stored, and IP
  addresses can be kept, anonymised or dropped. Scrubbing works from rules, so it can miss data that the rules do not
  describe. Review what your SDKs send.
- **Secrets at rest.** Notification channel secrets and TOTP secrets are encrypted with a key file (`secret.key`) and are
  never returned by the API. Backups can be encrypted on the server before upload.
- **Outbound requests.** Webhooks, uptime checks and other outbound requests refuse private and loopback addresses
  unless you allow them in `telltale.yml`.
- **No telemetry.** Telltale makes no outbound calls except those you configure.

## Your responsibilities

Telltale is provided as is, with no warranty. You are responsible for how you deploy it: keep the binary up to date, run
it as an unprivileged user (a systemd unit is provided in `deploy/`), put HTTPS in front of it, protect `telltale.yml`,
`secret.key` and your backup key, and restrict network access to what you need.
