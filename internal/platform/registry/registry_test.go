package registry

import (
	"errors"
	"strings"
	"testing"
)

type greeter interface{ Greet() string }

type english struct{ name string }

func (e english) Greet() string { return "hello " + e.name }

type cfg struct{ Name string }

func newEnglish(c cfg) (greeter, error) { return english{c.Name}, nil }

func TestOpenRegisteredDriver(t *testing.T) {
	r := New[greeter, cfg]("greeter")
	r.Register("en", newEnglish)

	g, err := r.Open("en", cfg{Name: "telltale"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := g.Greet(); got != "hello telltale" {
		t.Fatalf("Greet() = %q", got)
	}
}

func TestOpenUnknownDriverListsAvailable(t *testing.T) {
	r := New[greeter, cfg]("greeter")
	r.Register("en", newEnglish)
	r.Register("de", newEnglish)

	_, err := r.Open("fr", cfg{})
	if err == nil || !strings.Contains(err.Error(), `unknown greeter driver "fr" (available: [de en])`) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenWrapsFactoryError(t *testing.T) {
	boom := errors.New("boom")
	r := New[greeter, cfg]("greeter")
	r.Register("bad", func(cfg) (greeter, error) { return nil, boom })

	_, err := r.Open("bad", cfg{})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want wrapped boom", err)
	}
}

func TestRegisterPanicsOnProgrammingErrors(t *testing.T) {
	cases := map[string]func(r *Registry[greeter, cfg]){
		"empty name":  func(r *Registry[greeter, cfg]) { r.Register("", newEnglish) },
		"nil factory": func(r *Registry[greeter, cfg]) { r.Register("x", nil) },
		"duplicate": func(r *Registry[greeter, cfg]) {
			r.Register("en", newEnglish)
			r.Register("en", newEnglish)
		},
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			fn(New[greeter, cfg]("greeter"))
		})
	}
}
