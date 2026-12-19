// Package events models ingested events and their canonical representation.
package events

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/domain"
)

// Limits applied before anything is persisted.
const (
	MaxTypeLength           = 128
	MaxExternalIDLength     = 255
	MaxIdempotencyKeyLength = 255
	MaxPayloadDepth         = 64
)

// Event is an accepted event.
type Event struct {
	ID             uuid.UUID
	OrganizationID uuid.UUID
	ProjectID      uuid.UUID
	Type           string
	Payload        json.RawMessage
	ExternalID     *string
	OccurredAt     time.Time
	ReceivedAt     time.Time
	DeliveryCount  int // populated on reads
}

// Draft is a validated, canonicalised ingestion request.
type Draft struct {
	Type           string
	Payload        json.RawMessage // canonical JSON object
	ExternalID     *string
	OccurredAt     *time.Time
	IdempotencyKey string
	RequestHash    []byte
}

var typePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+(\.[a-zA-Z0-9_-]+)*$`)

// NewDraft validates a request and computes its stable hash.
func NewDraft(idempotencyKey, eventType string, payload json.RawMessage, externalID *string, occurredAt *time.Time) (Draft, error) {
	if err := ValidateIdempotencyKey(idempotencyKey); err != nil {
		return Draft{}, err
	}
	if len(eventType) > MaxTypeLength || !typePattern.MatchString(eventType) {
		return Draft{}, domain.Invalid("type", "must be dot-separated segments of letters, digits, _ or -, at most %d characters", MaxTypeLength)
	}
	if externalID != nil {
		if n := utf8.RuneCountInString(*externalID); n < 1 || n > MaxExternalIDLength || hasControl(*externalID) {
			return Draft{}, domain.Invalid("external_id", "must be 1-%d printable characters", MaxExternalIDLength)
		}
	}
	if occurredAt != nil {
		t := occurredAt.UTC().Truncate(time.Microsecond) // PostgreSQL precision
		if t.Year() < 1970 || t.Year() > 9999 {
			return Draft{}, domain.Invalid("occurred_at", "is out of range")
		}
		occurredAt = &t
	}
	canonical, err := Canonicalize(payload)
	if err != nil {
		return Draft{}, err
	}
	d := Draft{Type: eventType, Payload: canonical, ExternalID: externalID, OccurredAt: occurredAt, IdempotencyKey: idempotencyKey}
	d.RequestHash = d.hash()
	return d, nil
}

// ValidateIdempotencyKey bounds a client supplied idempotency key.
func ValidateIdempotencyKey(key string) error {
	if key == "" {
		return domain.Invalid("Idempotency-Key", "header is required")
	}
	if len(key) > MaxIdempotencyKeyLength || strings.ContainsFunc(key, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return domain.Invalid("Idempotency-Key", "must be 1-%d visible ASCII characters", MaxIdempotencyKeyLength)
	}
	return nil
}

func (d Draft) hash() []byte {
	// Encoding a struct gives a fixed field order; absent optional fields are
	// encoded as null, so they differ from every present value.
	b, _ := json.Marshal(struct {
		Type       string          `json:"type"`
		Payload    json.RawMessage `json:"payload"`
		ExternalID *string         `json:"external_id"`
		OccurredAt *time.Time      `json:"occurred_at"`
	}{d.Type, d.Payload, d.ExternalID, d.OccurredAt})
	sum := sha256.Sum256(b)
	return sum[:]
}

// Canonicalize parses a JSON object and re-encodes it with sorted keys and no
// insignificant whitespace. Number literals are preserved verbatim, so 1 and
// 1.0 are different payloads.
func Canonicalize(raw json.RawMessage) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, domain.Invalid("payload", "must be a JSON object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, domain.Invalid("payload", "must be a single JSON object")
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, domain.Invalid("payload", "must be a JSON object")
	}
	if err := checkValue(v, 1); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, domain.Invalid("payload", "cannot be encoded")
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

func checkValue(v any, depth int) error {
	if depth > MaxPayloadDepth {
		return domain.Invalid("payload", "must not nest deeper than %d levels", MaxPayloadDepth)
	}
	switch t := v.(type) {
	case string:
		// jsonb cannot represent U+0000.
		if strings.ContainsRune(t, 0) {
			return domain.Invalid("payload", "must not contain the NUL character")
		}
	case []any:
		for _, e := range t {
			if err := checkValue(e, depth+1); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range t {
			if strings.ContainsRune(k, 0) {
				return domain.Invalid("payload", "must not contain the NUL character")
			}
			if err := checkValue(e, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasControl(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}
