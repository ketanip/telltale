package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// ObservedOutcome is one item outcome as recorded by ingest (OutcomeRecorder port).
type ObservedOutcome struct {
	Index  int // ItemIndex; -1 when the source does not report it
	Type   string
	Kind   string
	Reason string
}

// Observation is everything the runner saw for one request.
type Observation struct {
	Response *Response
	// OutcomesRecorded is false when RecordOutcomes was not called for this request.
	OutcomesRecorded bool
	Outcomes         []ObservedOutcome
	// Records per list name (events, check_ins, ...), from the work units handed to the Queue port.
	Records map[string][]map[string]any
	// Problems are port-contract violations noticed while observing (e.g. TryEnqueue called twice).
	Problems []string
}

// CheckRequest compares one observation with its expect.yml entry and returns failure lines in the form
// "<sdk>/<scenario> <file> <path>: want <x>, got <y>".
func CheckRequest(fx *Fixture, rf *RequestFile, re *RequestExpect, obs *Observation, clientIP string) []string {
	env := MatchEnv{ClientIP: clientIP}
	if rf.Envelope != nil {
		env.HeaderEventID = rf.Envelope.EventID
	} else {
		env.HeaderEventIDErr = rf.DecodeErr
	}
	var ms []Mismatch
	add := func(path, want, got string) { ms = append(ms, Mismatch{path, want, got}) }
	for _, p := range obs.Problems {
		add("ports", "contract kept", p)
	}

	// response
	resp := obs.Response
	if resp.Status != re.Response.Status {
		add("response.status", fmt.Sprint(re.Response.Status), fmt.Sprintf("%d (body %s)", resp.Status, short(resp.Body)))
	}
	ms = append(ms, checkBody(re, resp, env)...)
	for _, h := range re.Response.Headers {
		vals := resp.Header.Values(h.Name)
		ms = append(ms, MatchString("response.headers."+h.Name, h.Value, strings.Join(vals, ", "), len(vals) > 0, env)...)
	}

	// items (outcomes)
	if re.HasItems {
		switch {
		case !obs.OutcomesRecorded:
			add("items", fmt.Sprintf("%d outcomes", len(re.Items)), "RecordOutcomes not called")
		case len(obs.Outcomes) != len(re.Items):
			add("items", fmt.Sprintf("%d outcomes %s", len(re.Items), itemsText(re.Items)),
				fmt.Sprintf("%d outcomes %s", len(obs.Outcomes), outcomesText(obs.Outcomes)))
		default:
			for i, it := range re.Items {
				o := obs.Outcomes[i]
				p := fmt.Sprintf("items[%d]", i)
				if o.Index >= 0 && o.Index != i {
					add(p+".index", fmt.Sprint(i), fmt.Sprint(o.Index))
				}
				if o.Type != it.Type {
					add(p+".type", it.Type, o.Type)
				}
				if o.Kind != it.Outcome {
					got := o.Kind
					if o.Reason != "" {
						got += " (reason " + o.Reason + ")"
					}
					add(p+".outcome", it.Outcome, got)
				}
				if it.Reason != "" && o.Reason != it.Reason {
					add(p+".reason", it.Reason, fmt.Sprintf("%q", o.Reason))
				}
			}
		}
	}

	// records
	for _, list := range RecordLists {
		want := re.Records[list]
		got := obs.Records[list]
		if len(want) != len(got) {
			add(list, fmt.Sprintf("%d records", len(want)), fmt.Sprintf("%d records", len(got)))
			continue
		}
		for i, rec := range want {
			for _, f := range rec.Fields {
				ms = append(ms, MatchField(fmt.Sprintf("%s[%d].%s", list, i, f.Name), f.Name, f.Value, got[i], env)...)
			}
		}
	}

	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = fmt.Sprintf("%s %s %s", fx.Scenario(), rf.Name, m)
	}
	return out
}

func checkBody(re *RequestExpect, resp *Response, env MatchEnv) []Mismatch {
	body := bytes.TrimSpace(resp.Body)
	switch re.Response.Body {
	case "none":
		if len(resp.Body) != 0 {
			return []Mismatch{{"response.body", "none (zero length)", short(resp.Body)}}
		}
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return []Mismatch{{"response.body", re.Response.Body + " (a JSON object)", short(resp.Body)}}
	}
	switch re.Response.Body {
	case "empty":
		if len(obj) != 0 {
			return []Mismatch{{"response.body", "{}", short(resp.Body)}}
		}
	case "id":
		want := env.HeaderEventID
		if re.Response.HasID {
			want = re.Response.ID
		}
		if want == "" {
			why := "no envelope header event_id"
			if env.HeaderEventIDErr != nil {
				why = env.HeaderEventIDErr.Error()
			}
			return []Mismatch{{"response.body.id", "the header event_id (" + why + ")", short(resp.Body)}}
		}
		id, ok := obj["id"].(string)
		if len(obj) != 1 || !ok || id != want {
			return []Mismatch{{"response.body", fmt.Sprintf(`{"id":%q}`, want), short(resp.Body)}}
		}
	case "error":
		d, ok := obj["detail"].(string)
		if !ok {
			return []Mismatch{{"response.body", `{"detail": <string>}`, short(resp.Body)}}
		}
		if re.Response.HasDetail {
			return MatchString("response.body.detail", re.Response.Detail, d, true, env)
		}
	}
	return nil
}

func itemsText(items []ItemExpect) string {
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = it.Type + ":" + it.Outcome
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func outcomesText(os []ObservedOutcome) string {
	parts := make([]string, len(os))
	for i, o := range os {
		parts[i] = o.Type + ":" + o.Kind
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func short(b []byte) string {
	if len(b) == 0 {
		return "<empty>"
	}
	if len(b) > 200 {
		return fmt.Sprintf("%q…", b[:200])
	}
	return fmt.Sprintf("%q", b)
}
