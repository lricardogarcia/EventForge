// Package ids generates identifiers.
package ids

import (
	"crypto/rand"
	"encoding/hex"
	"os"

	"github.com/google/uuid"
)

// New returns a time-ordered UUIDv7, which keeps B-tree inserts append-mostly.
func New() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// Instance names this process for leases and attempt history.
func Instance() string {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return host + "-" + hex.EncodeToString(b)
}
