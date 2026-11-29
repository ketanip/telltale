package search

import (
	"encoding/base64"
	"encoding/json"
	"hash/fnv"
)

// Cursor is the keyset position after the last issue of a page: its sort value and id. It is opaque to
// clients (base64url JSON) and bound to the query and sort it was made for.
type Cursor struct {
	Sort  Sort   `json:"s"`
	Value int64  `json:"v"`
	ID    int64  `json:"i"`
	Query uint32 `json:"q"` // fingerprint of Query.String()
}

func fingerprint(q Query) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(q.String()))
	return h.Sum32()
}

// EncodeCursor makes the cursor that continues q after the issue with this sort value and id.
func EncodeCursor(q Query, value, id int64) string {
	b, _ := json.Marshal(Cursor{Sort: q.Sort, Value: value, ID: id, Query: fingerprint(q)})
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor reads a cursor made by EncodeCursor for the same query and sort.
func DecodeCursor(q Query, s string) (Cursor, error) {
	bad := &Error{Pos: -1, Msg: "invalid cursor", Expected: []string{"the cursor of the previous page"}}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, bad
	}
	var c Cursor
	if err := json.Unmarshal(raw, &c); err != nil || c.ID <= 0 {
		return Cursor{}, bad
	}
	if c.Sort != q.Sort || c.Query != fingerprint(q) {
		return Cursor{}, &Error{Pos: -1, Msg: "cursor belongs to another query or sort; start from the first page"}
	}
	return c, nil
}
