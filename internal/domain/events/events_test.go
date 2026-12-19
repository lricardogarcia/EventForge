package events

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func draft(t *testing.T, payload string) Draft {
	t.Helper()
	d, err := NewDraft("key", "order.created", json.RawMessage(payload), nil, nil)
	if err != nil {
		t.Fatalf("%s: %v", payload, err)
	}
	return d
}

func TestHashIgnoresFormattingOnly(t *testing.T) {
	base := draft(t, `{"a":1,"b":{"x":[1,2],"y":"<é>"}}`)
	for _, same := range []string{
		"{ \"b\" : {\"y\":\"<\\u00e9>\",\n\"x\":[1, 2]}, \"a\":1 }",
		`{"a":1,"b":{"x":[1,2],"y":"\u003cé\u003e"}}`,
	} {
		if !bytes.Equal(base.RequestHash, draft(t, same).RequestHash) {
			t.Errorf("expected the same hash for %s", same)
		}
	}
	for _, other := range []string{`{"a":2,"b":{"x":[1,2],"y":"<é>"}}`, `{"a":1,"b":{"x":[2,1],"y":"<é>"}}`, `{"a":1.0,"b":{"x":[1,2],"y":"<é>"}}`, `{"a":"1","b":{"x":[1,2],"y":"<é>"}}`} {
		if bytes.Equal(base.RequestHash, draft(t, other).RequestHash) {
			t.Errorf("expected a different hash for %s", other)
		}
	}
}

func TestHashCoversEveryField(t *testing.T) {
	ext, at := "ext-1", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	make := func(typ string, e *string, o *time.Time) []byte {
		d, err := NewDraft("key", typ, json.RawMessage(`{}`), e, o)
		if err != nil {
			t.Fatal(err)
		}
		return d.RequestHash
	}
	base := make("a.b", nil, nil)
	for name, h := range map[string][]byte{"type": make("a.c", nil, nil), "external_id": make("a.b", &ext, nil), "occurred_at": make("a.b", nil, &at)} {
		if bytes.Equal(base, h) {
			t.Errorf("%s does not affect the hash", name)
		}
	}
	zoned := at.In(time.FixedZone("x", 3600))
	if !bytes.Equal(make("a.b", nil, &at), make("a.b", nil, &zoned)) {
		t.Error("the same instant in another zone must hash equally")
	}
}

func TestLargeNumbersSurviveCanonicalization(t *testing.T) {
	got, err := Canonicalize(json.RawMessage(`{"n":12345678901234567890.123456789}`))
	if err != nil || string(got) != `{"n":12345678901234567890.123456789}` {
		t.Fatalf("got %s, %v", got, err)
	}
}

func TestRejectsInvalidDrafts(t *testing.T) {
	long := strings.Repeat("x", 300)
	empty := ""
	deep := strings.Repeat(`{"a":`, 65) + "1" + strings.Repeat("}", 65)
	early := time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, f := range map[string]func() (Draft, error){
		"no key":        func() (Draft, error) { return NewDraft("", "a", json.RawMessage(`{}`), nil, nil) },
		"key with CR":   func() (Draft, error) { return NewDraft("a\rb", "a", json.RawMessage(`{}`), nil, nil) },
		"long key":      func() (Draft, error) { return NewDraft(long, "a", json.RawMessage(`{}`), nil, nil) },
		"empty type":    func() (Draft, error) { return NewDraft("k", "", json.RawMessage(`{}`), nil, nil) },
		"type spaces":   func() (Draft, error) { return NewDraft("k", "a b", json.RawMessage(`{}`), nil, nil) },
		"type dots":     func() (Draft, error) { return NewDraft("k", "a..b", json.RawMessage(`{}`), nil, nil) },
		"long type":     func() (Draft, error) { return NewDraft("k", long, json.RawMessage(`{}`), nil, nil) },
		"no payload":    func() (Draft, error) { return NewDraft("k", "a", nil, nil, nil) },
		"array payload": func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(`[]`), nil, nil) },
		"null payload":  func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(`null`), nil, nil) },
		"NUL value":     func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(`{"a":"\u0000"}`), nil, nil) },
		"NUL key":       func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(`{"\u0000":1}`), nil, nil) },
		"too deep":      func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(deep), nil, nil) },
		"empty ext id":  func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(`{}`), &empty, nil) },
		"ancient":       func() (Draft, error) { return NewDraft("k", "a", json.RawMessage(`{}`), nil, &early) },
	} {
		if _, err := f(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func FuzzCanonicalizeIsIdempotent(f *testing.F) {
	for _, s := range []string{`{}`, `{"a":[1,2.50,"\ud800"],"b":null}`, `{"a":1,"a":2}`, `{"x":1e400}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		once, err := Canonicalize(json.RawMessage(in))
		if err != nil {
			t.Skip()
		}
		twice, err := Canonicalize(once)
		if err != nil || !bytes.Equal(once, twice) {
			t.Fatalf("not idempotent: %s -> %s (%v)", once, twice, err)
		}
	})
}
