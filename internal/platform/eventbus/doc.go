// Package eventbus is the in-process domain event bus modules use to talk without importing each
// other (e.g. errortracker publishes IssueRegressed; alerts subscribes). It is a port: the
// in-memory adapter is v1, a networked one can replace it for multi-node installs.
package eventbus
