// Package crypto implements password hashing and encryption of secrets at rest.
package crypto

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"

	"github.com/lricardogarcia/EventForge/internal/domain/deliveries"
)

// Keyring encrypts endpoint signing secrets with AES-256-GCM. Each ciphertext
// is bound to its endpoint through the additional data, so a row copied onto
// another endpoint fails to decrypt.
type Keyring struct {
	aeads  map[int]cipher.AEAD
	active int
}

// NewKeyring builds a keyring. New secrets use the active version; older
// versions stay available for decryption.
func NewKeyring(keys map[int][]byte, active int) (*Keyring, error) {
	k := &Keyring{aeads: make(map[int]cipher.AEAD, len(keys)), active: active}
	for v, key := range keys {
		if len(key) != 32 {
			return nil, errors.New("master keys must be 32 bytes")
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		if k.aeads[v], err = cipher.NewGCM(block); err != nil {
			return nil, err
		}
	}
	if k.aeads[active] == nil {
		return nil, errors.New("active master key is missing")
	}
	return k, nil
}

// Seal encrypts a secret for one endpoint.
func (k *Keyring) Seal(endpointID uuid.UUID, secret string) (deliveries.SealedSecret, error) {
	aead := k.aeads[k.active]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return deliveries.SealedSecret{}, err
	}
	return deliveries.SealedSecret{Ciphertext: aead.Seal(nonce, nonce, []byte(secret), endpointID[:]), KeyVersion: k.active}, nil
}

// Open decrypts a secret.
func (k *Keyring) Open(endpointID uuid.UUID, s deliveries.SealedSecret) (string, error) {
	aead, ok := k.aeads[s.KeyVersion]
	if !ok {
		return "", fmt.Errorf("master key version %d is not configured", s.KeyVersion)
	}
	if len(s.Ciphertext) < aead.NonceSize() {
		return "", errors.New("signing secret ciphertext is truncated")
	}
	n := aead.NonceSize()
	plain, err := aead.Open(nil, s.Ciphertext[:n], s.Ciphertext[n:], endpointID[:])
	if err != nil {
		return "", errors.New("signing secret cannot be decrypted")
	}
	return string(plain), nil
}

// Argon2id parameters follow the OWASP minimum recommendation (19 MiB, t=2).
const (
	argonMemory  = 19 * 1024
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
	argonSaltLen = 16
)

// Hasher hashes passwords with Argon2id, bounding concurrent work so that a
// burst of logins cannot exhaust memory.
type Hasher struct {
	slots chan struct{}
	dummy string
}

// NewHasher allows at most parallel concurrent hash computations.
func NewHasher(parallel int) *Hasher {
	h := &Hasher{slots: make(chan struct{}, parallel)}
	h.dummy, _ = h.Hash(context.Background(), "timing-equalisation")
	return h
}

func (h *Hasher) acquire(ctx context.Context) error {
	select {
	case h.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Hash returns a PHC formatted Argon2id hash.
func (h *Hasher) Hash(ctx context.Context, password string) (string, error) {
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer func() { <-h.slots }()
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// Verify checks a password in constant time. An empty hash (unknown account)
// still performs the full computation so that timing does not reveal accounts.
func (h *Hasher) Verify(ctx context.Context, hash, password string) (bool, error) {
	known := hash != ""
	if !known {
		hash = h.dummy
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("unsupported password hash")
	}
	var version, memory, iterations, threads int
	if _, err := fmt.Sscanf(parts[2]+" "+parts[3], "v=%d m=%d,t=%d,p=%d", &version, &memory, &iterations, &threads); err != nil || version != argon2.Version {
		return false, errors.New("unsupported password hash parameters")
	}
	if memory < 8 || memory > 1<<20 || iterations < 1 || iterations > 100 || threads < 1 || threads > 64 {
		return false, errors.New("password hash parameters out of range")
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 || len(want) > 128 {
		return false, errors.New("malformed password hash")
	}
	if err := h.acquire(ctx); err != nil {
		return false, err
	}
	defer func() { <-h.slots }()
	//nolint:gosec // all values were range checked above
	got := argon2.IDKey([]byte(password), salt, uint32(iterations), uint32(memory), uint8(threads), uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1 && known, nil
}
