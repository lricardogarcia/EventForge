package webhooks

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Header names sent with every webhook request.
const (
	HeaderEventID    = "X-EventForge-Event-Id"
	HeaderDeliveryID = "X-EventForge-Delivery-Id"
	HeaderAttempt    = "X-EventForge-Attempt"
	HeaderTimestamp  = "X-EventForge-Timestamp"
	HeaderSignature  = "X-EventForge-Signature"
)

const secretPrefix = "whsec_"

// NewSigningSecret returns a 256-bit secret. The whole string, prefix
// included, is the HMAC key.
func NewSigningSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("system randomness unavailable: " + err.Error())
	}
	return secretPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// Sign builds the signature header value. During a rotation overlap there are
// two secrets and therefore two comma separated entries, newest first.
func Sign(timestamp int64, body []byte, secrets ...string) string {
	parts := make([]string, len(secrets))
	for i, s := range secrets {
		parts[i] = "v1=" + hex.EncodeToString(mac(s, strconv.FormatInt(timestamp, 10), body))
	}
	return strings.Join(parts, ",")
}

func mac(secret, timestamp string, body []byte) []byte {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(timestamp))
	h.Write([]byte{'.'})
	h.Write(body)
	return h.Sum(nil)
}

// Verification failures.
var (
	ErrTimestampInvalid  = errors.New("webhook timestamp is missing or malformed")
	ErrTimestampStale    = errors.New("webhook timestamp is outside the tolerance window")
	ErrSignatureMismatch = errors.New("webhook signature does not match")
)

// Verify is the reference receiver-side check: timestamp freshness first, then
// a constant-time comparison against every v1 entry.
func Verify(secret, timestampHeader, signatureHeader string, body []byte, now time.Time, tolerance time.Duration) error {
	ts, err := strconv.ParseInt(timestampHeader, 10, 64)
	if err != nil {
		return ErrTimestampInvalid
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return ErrTimestampStale
	}
	want := mac(secret, timestampHeader, body)
	for part := range strings.SplitSeq(signatureHeader, ",") {
		hexSig, ok := strings.CutPrefix(strings.TrimSpace(part), "v1=")
		if !ok {
			continue
		}
		if got, err := hex.DecodeString(hexSig); err == nil && hmac.Equal(got, want) {
			return nil
		}
	}
	return ErrSignatureMismatch
}
