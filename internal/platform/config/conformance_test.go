package config

import (
	"strings"
	"testing"
)

func TestConformanceOffByDefault(t *testing.T) {
	cfg, err := Parse([]byte("url: http://localhost:7419\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Conformance.Enabled {
		t.Fatal("conformance must be off by default")
	}
}

func TestConformanceNeedsLoopbackListen(t *testing.T) {
	const base = "url: http://127.0.0.1:7419\nserver: {listen: %q, tls: {mode: \"off\"}}\nconformance: {enabled: true}\n"
	for _, listen := range []string{"127.0.0.1:18080", "[::1]:18080", "localhost:18080", "127.0.0.2:1"} {
		if _, err := Parse([]byte(strings.Replace(base, "%q", `"`+listen+`"`, 1))); err != nil {
			t.Errorf("listen %s: %v", listen, err)
		}
	}
	for _, listen := range []string{":7419", "0.0.0.0:7419", "192.0.2.10:7419", "[::]:7419", "example.com:7419"} {
		_, err := Parse([]byte(strings.Replace(base, "%q", `"`+listen+`"`, 1)))
		if err == nil || !strings.Contains(err.Error(), "conformance.enabled needs server.listen on a loopback address") {
			t.Errorf("listen %s: err = %v, want the loopback error", listen, err)
		}
	}
	// Off: any listener is fine.
	if _, err := Parse([]byte("url: http://127.0.0.1:7419\nserver: {listen: \":7419\", tls: {mode: \"off\"}}\nconformance: {enabled: false}\n")); err != nil {
		t.Fatal(err)
	}
}
