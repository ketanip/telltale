// Package notifications delivers messages through channels (D13). v1 channels: email (SMTP, STARTTLS or
// TLS), Slack (incoming webhook), webhook (JSON, HMAC-SHA-256 signed with a timestamp, replay-safe) and
// Telegram (Bot API). Each is an Adapter in the Adapters registry and describes its settings with a Schema the
// UI renders as a form; secret fields are sealed with a Sealer (AES-256-GCM, NewAESSealer over the install's
// master key) before they reach the database and are never returned (rule 10: the API sees "set").
//
// Notify queues a message as rows of the delivery log (notification_deliveries) and returns at once; the
// in-process worker (Run) sends them, retries with backoff (30s, 2m, 10m, 30m, 1h, … up to max_attempts) and
// prunes old rows. SendTest sends to one channel synchronously. Templates (templates.go) render text + HTML
// e-mail, Slack blocks, Telegram MarkdownV2 and the webhook body, branded with the app name, logo and footer
// (D25, BuildBrand). Personal preferences (e-mail alerts, weekly digest) and the weekly digest job
// (RunDigest, DigestSource; SQL adapter in digestsql) are task 8.4.
//
// Read: channel.go (port, schema, registry), service.go (channels), deliveries.go (queue, worker, log),
// prefs.go, digest.go.
package notifications
