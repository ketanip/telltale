// Package projects owns projects, DSN keys (create, rotate, disable), per-project settings, quotas
// and inbound filter configuration.
//
// # Contents
//
// Repository is the write/read side for projects and DSN keys; every write is one db.Write transaction
// that also inserts its activity_log row (D18) for the Actor the caller passes in. KeyResolver implements
// ingest.KeyResolver with a TTL cache; Repository.OnChange(resolver.InvalidateProject) keeps it fresh.
package projects
