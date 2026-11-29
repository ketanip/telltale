package config

import (
	"errors"
	"fmt"
	"net"
)

// Conformance holds the `conformance:` section: the test-only endpoints of the live SDK conformance suite
// (test/conformance, README "Live mode"). Off by default and never set in production: when on, Telltale
// mounts POST /__conformance/setup (creates or resets a project with a fixed id and DSN keys, without
// authentication) and GET /__conformance/observations/{seq}, so it refuses to start unless server.listen is a
// loopback address.
type Conformance struct {
	Enabled bool `yaml:"enabled"`
}

// validate allows the section only on a loopback listener (127.0.0.0/8, ::1 or localhost with a port).
func (c Conformance) validate(listen string) []error {
	if !c.Enabled {
		return nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err == nil {
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			err = errors.New("not a loopback address")
		}
	}
	if err != nil {
		return []error{fmt.Errorf("conformance.enabled needs server.listen on a loopback address such as 127.0.0.1:7419 "+
			"(got %q: %v); the conformance endpoints are unauthenticated and test-only", listen, err)}
	}
	return nil
}
