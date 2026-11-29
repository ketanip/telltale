package scrub

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ketanip/telltale/internal/modules/ingest"
	"github.com/ketanip/telltale/internal/platform/config"
)

const F = config.DefaultReplacement

func mustNew(t testing.TB, sets []string, mode string, mod func(*config.Scrubbing)) *Scrubber {
	t.Helper()
	on := true
	sc := config.Scrubbing{Enabled: &on, RuleSets: sets, Replacement: F, IP: config.IPKeep}
	if mod != nil {
		mod(&sc)
	}
	s, err := New(config.Privacy{Scrubbing: sc}, mode)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

// decode parses JSON the way ingest does (json.Number numbers).
func decode(t testing.TB, s string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return m
}

func encode(t testing.TB, m map[string]any) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(b.String())
}

func scrubEvent(t testing.TB, s *Scrubber, in string) map[string]any {
	t.Helper()
	m := decode(t, in)
	s.Scrub(context.Background(), ingest.ScrubInput{Type: ingest.ItemEvent, Payload: m})
	return m
}

// assertJSON compares the scrubbed payload with the expected JSON.
func assertJSON(t *testing.T, got map[string]any, want string) {
	t.Helper()
	w := decode(t, want)
	if !reflect.DeepEqual(got, w) {
		t.Errorf("got  %s\nwant %s", encode(t, got), encode(t, w))
	}
}

func TestRuleSets(t *testing.T) {
	all := config.AllRuleSets
	cases := []struct {
		name string
		sets []string
		in   string
		want string
	}{
		{"passwords keys", []string{config.RuleSetPasswords},
			`{"extra":{"password":"hunter2","DB_PASSWD":"x","user_pwd":1,"Client-Secret":"s","passphrase":"p","api_key":"k","ApiKey":"k","private_key":"pk","privateKey":"pk","credentials":{"a":"b"},"refresh_token":"t","MYSQL_PWD":"m","note":"ok","pw":null}}`,
			`{"extra":{"password":"[Filtered]","DB_PASSWD":"[Filtered]","user_pwd":"[Filtered]","Client-Secret":"[Filtered]","passphrase":"[Filtered]","api_key":"[Filtered]","ApiKey":"[Filtered]","private_key":"[Filtered]","privateKey":"[Filtered]","credentials":"[Filtered]","refresh_token":"[Filtered]","MYSQL_PWD":"[Filtered]","note":"ok","pw":null}}`},
		{"passwords off leaves keys", []string{config.RuleSetCardNumbers},
			`{"extra":{"password":"hunter2"}}`, `{"extra":{"password":"hunter2"}}`},
		{"auth headers object", []string{config.RuleSetAuthHeaders},
			`{"request":{"headers":{"Authorization":"Token abc","Proxy-Authorization":"x","X-Api-Key":"k","X-Sentry-Auth":"Sentry sentry_key=abc","X-Auth-Token":"t","X-CSRF-Token":"c","Accept":"*/*","X-Custom":"Bearer abc.def"}}}`,
			`{"request":{"headers":{"Authorization":"[Filtered]","Proxy-Authorization":"[Filtered]","X-Api-Key":"[Filtered]","X-Sentry-Auth":"[Filtered]","X-Auth-Token":"[Filtered]","X-CSRF-Token":"[Filtered]","Accept":"*/*","X-Custom":"[Filtered]"}}}`},
		{"auth headers pairs and env", []string{config.RuleSetAuthHeaders},
			`{"request":{"headers":[["authorization","Basic dXNlcjpwYXNz"],["Accept","text/html"]],"env":{"HTTP_AUTHORIZATION":"x","SERVER_NAME":"web-1"}}}`,
			`{"request":{"headers":[["authorization","[Filtered]"],["Accept","text/html"]],"env":{"HTTP_AUTHORIZATION":"[Filtered]","SERVER_NAME":"web-1"}}}`},
		{"bearer value anywhere", []string{config.RuleSetAuthHeaders},
			`{"extra":{"hdr":"bearer eyJhbGciOi","msg":"no bearer here"}}`,
			`{"extra":{"hdr":"[Filtered]","msg":"no bearer here"}}`},
		{"cookies", []string{config.RuleSetCookies},
			`{"request":{"cookies":{"sid":"abc","theme":"dark"},"headers":{"Cookie":"sid=abc","Set-Cookie":"sid=abc; HttpOnly"}},"extra":{"session_key":"k","SessionId":"s","csrftoken":"c"}}`,
			`{"request":{"cookies":{"sid":"[Filtered]","theme":"[Filtered]"},"headers":{"Cookie":"[Filtered]","Set-Cookie":"[Filtered]"}},"extra":{"session_key":"[Filtered]","SessionId":"[Filtered]","csrftoken":"[Filtered]"}}`},
		{"cookie string", []string{config.RuleSetCookies},
			`{"request":{"cookies":"sid=abc; theme=dark"}}`, `{"request":{"cookies":"[Filtered]"}}`},
		{"card numbers", []string{config.RuleSetCardNumbers},
			`{"message":"paid with 4111 1111 1111 1111 today","extra":{"c":"4111-1111-1111-1111","n":4111111111111111,"bad":"4111111111111112","ref":"5555555555554444","amex":"378282246310005","short":"411111111111","ts":"1764401100.4111111111111111"}}`,
			`{"message":"paid with [Filtered] today","extra":{"c":"[Filtered]","n":"[Filtered]","bad":"4111111111111112","ref":"[Filtered]","amex":"[Filtered]","short":"411111111111","ts":"1764401100.4111111111111111"}}`},
		{"national ids", []string{config.RuleSetNationalIDs},
			`{"message":"ssn 123-45-6789 on file","extra":{"date":"2026-11-29","id":"x123-45-67890"}}`,
			`{"message":"ssn [Filtered] on file","extra":{"date":"2026-11-29","id":"x123-45-67890"}}`},
		{"emails", []string{config.RuleSetEmails},
			`{"user":{"id":"u1","email":"not-an-address"},"message":"mail jane.doe@example.com and a.b+c@sub.example.org","extra":{"pkg":"lib@1.2.3"}}`,
			`{"user":{"id":"u1","email":"[Filtered]"},"message":"mail [Filtered] and [Filtered]","extra":{"pkg":"lib@1.2.3"}}`},
		{"emails off keeps user.email", []string{config.RuleSetPasswords},
			`{"user":{"email":"jane.doe@example.com"}}`, `{"user":{"email":"jane.doe@example.com"}}`},
		{"query string", []string{config.RuleSetPasswords, config.RuleSetEmails},
			`{"request":{"url":"https://app.example.com/login?user=jane%40example.com&token=abc&page=2#top","query_string":"user=jane%40example.com&token=abc&page=2"}}`,
			`{"request":{"url":"https://app.example.com/login?user=[Filtered]&token=[Filtered]&page=2#top","query_string":"user=[Filtered]&token=[Filtered]&page=2"}}`},
		{"query forms", []string{config.RuleSetPasswords},
			`{"request":{"query_string":[["token","abc"],["q","x"]],"data":{"password":"p","name":"n"}}}`,
			`{"request":{"query_string":[["token","[Filtered]"],["q","x"]],"data":{"password":"[Filtered]","name":"n"}}}`},
		{"all sets everywhere", all,
			`{"exception":{"values":[{"type":"ValueError","module":"app.pay","value":"card 4111111111111111 for jane.doe@example.com","stacktrace":{"frames":[{"filename":"app/pay.py","function":"charge","lineno":3,"context_line":"charge(card)","vars":{"card":"4111111111111111","password":"p","amount":"1999"}}]}}]},"threads":{"values":[{"stacktrace":{"frames":[{"vars":{"email":"jane.doe@example.com"}}]}}]},"tags":{"customer":"jane.doe@example.com","api_token":"x","plan":"pro"},"breadcrumbs":{"values":[{"message":"login jane.doe@example.com","data":{"secret":"s"}}]},"contexts":{"trace":{"trace_id":"3630683752634b29b331e1cd92c0d20b","span_id":"bbef8cd47e01957b"},"order":{"card":"4111111111111111"}},"logentry":{"message":"user %s","params":["jane.doe@example.com"]}}`,
			`{"exception":{"values":[{"type":"ValueError","module":"app.pay","value":"card [Filtered] for [Filtered]","stacktrace":{"frames":[{"filename":"app/pay.py","function":"charge","lineno":3,"context_line":"charge(card)","vars":{"card":"[Filtered]","password":"[Filtered]","amount":"1999"}}]}}]},"threads":{"values":[{"stacktrace":{"frames":[{"vars":{"email":"[Filtered]"}}]}}]},"tags":{"customer":"[Filtered]","api_token":"[Filtered]","plan":"pro"},"breadcrumbs":{"values":[{"message":"login [Filtered]","data":{"secret":"[Filtered]"}}]},"contexts":{"trace":{"trace_id":"3630683752634b29b331e1cd92c0d20b","span_id":"bbef8cd47e01957b"},"order":{"card":"[Filtered]"}},"logentry":{"message":"user %s","params":["[Filtered]"]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := mustNew(t, tc.sets, config.ModeNone, nil)
			assertJSON(t, scrubEvent(t, s, tc.in), tc.want)
		})
	}
}

func TestNeverTouchesCodeIdentity(t *testing.T) {
	s := mustNew(t, config.AllRuleSets, config.ModeStrict, func(c *config.Scrubbing) {
		c.IP = config.IPDrop
		c.Patterns = []string{`.+`} // matches every string value it is allowed to touch
	})
	in := `{"event_id":"02ef32826161458ab2d30787f01e6af3","timestamp":"2026-11-29T07:25:00Z","level":"error","platform":"node","release":"app@4111111111111111","dist":"jane@example.com","environment":"production","sdk":{"name":"sentry.javascript.node","version":"11.20.0"},"fingerprint":["password","4111111111111111"],"exception":{"values":[{"type":"TokenError","module":"secret.mod","stacktrace":{"frames":[{"filename":"/app/secret.js","abs_path":"/app/secret.js","module":"secret","function":"getPassword","lineno":53,"colno":9,"context_line":"const password = 'x';"}]}}]}}`
	assertJSON(t, scrubEvent(t, s, in), in)
}

func TestFrameVarsKeptInEveryMode(t *testing.T) {
	for _, mode := range config.ComplianceModes {
		s := mustNew(t, config.AllRuleSets, mode, func(c *config.Scrubbing) { c.IP = config.IPDrop })
		got := scrubEvent(t, s, `{"exception":{"values":[{"stacktrace":{"frames":[{"vars":{"amount":"1999","password":"p"}}]}}]}}`)
		assertJSON(t, got, `{"exception":{"values":[{"stacktrace":{"frames":[{"vars":{"amount":"1999","password":"[Filtered]"}}]}}]}}`)
	}
}

func TestModeRemovals(t *testing.T) {
	in := `{"request":{"url":"https://x.example/p?q=1&page=2","data":{"a":1},"cookies":{"c":"v"},"query_string":"q=1&page=2","method":"POST"},"user":{"id":"u1","username":"jdoe","name":"Jane","geo":{"city":"X"},"email":"jane.doe@example.com","segment":"pro"},"extra":{"k":"v"},"breadcrumbs":{"values":[{"message":"m","data":{"k":"v"}}]}}`
	cases := map[string]string{
		config.ModeNone:   in,
		config.ModeGDPR:   in,
		config.ModeHIPAA:  `{"request":{"url":"https://x.example/p?q=[Filtered]&page=[Filtered]","query_string":"q=[Filtered]&page=[Filtered]","method":"POST"},"user":{"id":"u1","email":"jane.doe@example.com","segment":"pro"},"extra":{"k":"v"},"breadcrumbs":{"values":[{"message":"m","data":{"k":"v"}}]}}`,
		config.ModeStrict: `{"request":{"url":"https://x.example/p?q=[Filtered]&page=[Filtered]","query_string":"q=[Filtered]&page=[Filtered]","method":"POST"},"user":{"id":"u1","segment":"pro"},"breadcrumbs":{"values":[{"message":"m"}]}}`,
	}
	for mode, want := range cases {
		t.Run(mode, func(t *testing.T) {
			// No rule sets, so only the mode's removals act.
			s := mustNew(t, []string{}, mode, nil)
			assertJSON(t, scrubEvent(t, s, in), want)
		})
	}
}

func TestScrubbingDisabledStillHandlesIP(t *testing.T) {
	s := mustNew(t, config.AllRuleSets, config.ModeNone, func(c *config.Scrubbing) {
		off := false
		c.Enabled = &off
		c.IP = config.IPAnonymize
	})
	got := scrubEvent(t, s, `{"user":{"email":"jane.doe@example.com","ip_address":"203.0.113.77"},"extra":{"password":"p"}}`)
	assertJSON(t, got, `{"user":{"email":"jane.doe@example.com","ip_address":"203.0.113.0"},"extra":{"password":"p"}}`)
}

func TestIPModes(t *testing.T) {
	in := `{"user":{"ip_address":"203.0.113.77"},"request":{"env":{"REMOTE_ADDR":"2001:db8:abcd:12:1:2:3:4"},"headers":{"X-Forwarded-For":"203.0.113.77, 198.51.100.9","X-Real-IP":"::ffff:198.51.100.9","CF-Connecting-IP":"not-an-ip","True-Client-IP":"198.51.100.9","Accept":"*/*"}}}`
	cases := map[string]string{
		config.IPKeep:      in,
		config.IPAnonymize: `{"user":{"ip_address":"203.0.113.0"},"request":{"env":{"REMOTE_ADDR":"2001:db8:abcd::"},"headers":{"X-Forwarded-For":"203.0.113.0, 198.51.100.0","X-Real-IP":"198.51.100.0","True-Client-IP":"198.51.100.0","Accept":"*/*"}}}`,
		config.IPDrop:      `{"user":{},"request":{"env":{},"headers":{"Accept":"*/*"}}}`,
	}
	for mode, want := range cases {
		t.Run(mode, func(t *testing.T) {
			s := mustNew(t, nil, config.ModeNone, func(c *config.Scrubbing) { c.IP = mode })
			assertJSON(t, scrubEvent(t, s, in), want)
		})
	}
}

func TestIPHeaderPairs(t *testing.T) {
	s := mustNew(t, nil, config.ModeNone, func(c *config.Scrubbing) { c.IP = config.IPDrop })
	got := scrubEvent(t, s, `{"request":{"headers":[["X-Forwarded-For","203.0.113.7"],["Accept","*/*"]]}}`)
	assertJSON(t, got, `{"request":{"headers":[["Accept","*/*"]]}}`)
	s = mustNew(t, nil, config.ModeNone, func(c *config.Scrubbing) { c.IP = config.IPAnonymize })
	got = scrubEvent(t, s, `{"request":{"headers":[["x-real-ip","203.0.113.7"]]}}`)
	assertJSON(t, got, `{"request":{"headers":[["x-real-ip","203.0.113.0"]]}}`)
}

func TestSessionsAndCheckIns(t *testing.T) {
	s := mustNew(t, config.AllRuleSets, config.ModeNone, func(c *config.Scrubbing) { c.IP = config.IPAnonymize })
	ctx := context.Background()

	sess := decode(t, `{"sid":"abc","did":"jane.doe@example.com","attrs":{"release":"app@1","ip_address":"203.0.113.77"}}`)
	s.Scrub(ctx, ingest.ScrubInput{Type: ingest.ItemSession, Payload: sess})
	assertJSON(t, sess, `{"sid":"abc","did":"[Filtered]","attrs":{"release":"app@1","ip_address":"203.0.113.0"}}`)

	agg := decode(t, `{"aggregates":[{"started":"x","did":"jane.doe@example.com","exited":1}],"attrs":{"release":"app@1","ip_address":"2001:db8::1"}}`)
	s.Scrub(ctx, ingest.ScrubInput{Type: ingest.ItemSessions, Payload: agg})
	assertJSON(t, agg, `{"aggregates":[{"started":"x","did":"[Filtered]","exited":1}],"attrs":{"release":"app@1","ip_address":"2001:db8::"}}`)

	ci := decode(t, `{"check_in_id":"x","monitor_slug":"nightly","status":"ok","contexts":{"trace":{"trace_id":"3630683752634b29b331e1cd92c0d20b"},"job":{"api_token":"t","owner":"ops@example.com"}}}`)
	s.Scrub(ctx, ingest.ScrubInput{Type: ingest.ItemCheckIn, Payload: ci})
	assertJSON(t, ci, `{"check_in_id":"x","monitor_slug":"nightly","status":"ok","contexts":{"trace":{"trace_id":"3630683752634b29b331e1cd92c0d20b"},"job":{"api_token":"[Filtered]","owner":"[Filtered]"}}}`)

	// client reports and unknown types are left alone; nil payloads do not panic
	s.Scrub(ctx, ingest.ScrubInput{Type: ingest.ItemClientReport, Payload: decode(t, `{"x":"jane.doe@example.com"}`)})
	s.Scrub(ctx, ingest.ScrubInput{Type: ingest.ItemEvent})
}

func TestCustomFieldsPatternsReplacement(t *testing.T) {
	s := mustNew(t, nil, config.ModeNone, func(c *config.Scrubbing) {
		c.Fields = []string{"Diagnosis"}
		c.Patterns = []string{`MRN-\d{6}`}
		c.Replacement = "***"
	})
	got := scrubEvent(t, s, `{"extra":{"primary_diagnosis":"flu","note":"patient MRN-123456 seen"},"message":"MRN-654321"}`)
	assertJSON(t, got, `{"extra":{"primary_diagnosis":"***","note":"patient *** seen"},"message":"***"}`)
}

func TestNewErrors(t *testing.T) {
	if _, err := New(config.Privacy{}, "soc2"); err == nil {
		t.Error("unknown mode accepted")
	}
	if _, err := New(config.Privacy{Scrubbing: config.Scrubbing{RuleSets: []string{"nope"}}}, ""); err == nil {
		t.Error("unknown rule set accepted")
	}
	if _, err := New(config.Privacy{Scrubbing: config.Scrubbing{Patterns: []string{"("}}}, ""); err == nil {
		t.Error("bad pattern accepted")
	}
	if _, err := New(config.Privacy{Scrubbing: config.Scrubbing{IP: "hash"}}, ""); err == nil {
		t.Error("bad ip accepted")
	}
	// Zero config: rule scrubbing off (D30: store everything unless switched on), default replacement, ip keep.
	s, err := New(config.Privacy{}, "")
	if err != nil || s.rules || s.repl != F || s.ip != 0 {
		t.Fatalf("zero config: %+v, %v", s, err)
	}
}

func TestLuhn(t *testing.T) {
	cases := map[string]bool{
		"4111111111111111": true,  // Visa test number
		"4111111111111112": false, // check digit off by one
		"5555555555554444": true,  // Mastercard test
		"378282246310005":  true,  // Amex test (15)
		"6011111111111117": true,  // Discover test
		"4222222222222":    true,  // 13-digit Visa test
		"0000000000000000": true,  // passes Luhn; still a 16-digit run
		"1234567812345678": false,
		"79927398713":      true, // classic Luhn example (too short to be a card)
	}
	for in, want := range cases {
		if got := luhn([]byte(in)); got != want {
			t.Errorf("luhn(%s) = %v, want %v", in, got, want)
		}
	}
	if isCardNumber("79927398713") {
		t.Error("11 digits is not a card number")
	}
	if !isCardNumber("4222222222222") {
		t.Error("13-digit Visa not detected")
	}
}

func TestReplaceCards(t *testing.T) {
	cases := map[string]string{
		"4111111111111111":                      F,
		"card:4111111111111111.":                "card:" + F + ".",
		"a 4111 1111 1111 1111 b":               "a " + F + " b",
		"x4111111111111111":                     "x4111111111111111", // glued to letters
		"41111111111111110":                     "41111111111111110", // 17 digits, fails Luhn
		"4111111111111111 and 5555555555554444": F + " and " + F,
		"4111  1111 1111 1111":                  "4111  1111 1111 1111", // double space breaks the run
		"1.4111111111111111":                    "1.4111111111111111",   // fraction digits
		"4111111111111111.5":                    "4111111111111111.5",   // integer part of a decimal
		"order 42, amount 1999":                 "order 42, amount 1999",
		"":                                      "",
	}
	for in, want := range cases {
		got, changed := replaceCards(in, F)
		if got != want || changed != (in != want) {
			t.Errorf("replaceCards(%q) = %q, %v; want %q", in, got, changed, want)
		}
	}
}

func TestAnonymizeIP(t *testing.T) {
	cases := map[string]string{
		"203.0.113.77":              "203.0.113.0",
		"203.0.113.0":               "203.0.113.0",
		"2001:db8:abcd:12::1":       "2001:db8:abcd::",
		"::ffff:198.51.100.9":       "198.51.100.0",
		"fe80::1%eth0":              "fe80::",
		"2001:db8:abcd:ffff:ffff::": "2001:db8:abcd::",
	}
	for in, want := range cases {
		got, ok := anonymizeIP(in)
		if !ok || got != want {
			t.Errorf("anonymizeIP(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "{{auto}}", "not-an-ip", "203.0.113"} {
		if _, ok := anonymizeIP(bad); ok {
			t.Errorf("anonymizeIP(%q) ok", bad)
		}
	}
}

func TestQueryStringUnchangedDoesNotAllocate(t *testing.T) {
	s := mustNew(t, config.DefaultRuleSets, config.ModeNone, nil)
	q := "page=2&sort=asc&q=hello" // percent-encoded values are decoded for matching, which allocates
	allocs := testing.AllocsPerRun(100, func() {
		if out, changed := s.queryString(q); changed || out != q {
			t.Fatal("changed")
		}
	})
	if allocs != 0 {
		t.Errorf("queryString allocs = %v, want 0", allocs)
	}
}
