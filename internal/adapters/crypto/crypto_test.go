package crypto

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestKeyringBindsSecretsToTheirEndpoint(t *testing.T) {
	k, err := NewKeyring(map[int][]byte{1: bytes.Repeat([]byte{1}, 32)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	a, b := uuid.New(), uuid.New()
	sealed, err := k.Seal(a, "whsec_value")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed.Ciphertext, []byte("whsec_value")) {
		t.Fatal("stored in the clear")
	}
	if got, err := k.Open(a, sealed); err != nil || got != "whsec_value" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := k.Open(b, sealed); err == nil {
		t.Fatal("a ciphertext moved to another endpoint must not decrypt")
	}
	again, _ := k.Seal(a, "whsec_value")
	if bytes.Equal(again.Ciphertext, sealed.Ciphertext) {
		t.Fatal("nonce reuse")
	}
	sealed.Ciphertext[len(sealed.Ciphertext)-1] ^= 1
	if _, err := k.Open(a, sealed); err == nil {
		t.Fatal("tampering not detected")
	}
	sealed.Ciphertext = sealed.Ciphertext[:4]
	if _, err := k.Open(a, sealed); err == nil {
		t.Fatal("truncation not detected")
	}
}

func TestKeyringRotation(t *testing.T) {
	key1, key2 := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	old, _ := NewKeyring(map[int][]byte{1: key1}, 1)
	id := uuid.New()
	sealed, _ := old.Seal(id, "s")
	both, err := NewKeyring(map[int][]byte{1: key1, 2: key2}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := both.Open(id, sealed); err != nil || got != "s" {
		t.Fatalf("old version unreadable: %v", err)
	}
	if fresh, _ := both.Seal(id, "s"); fresh.KeyVersion != 2 {
		t.Fatal("new secrets must use the active key")
	}
	only2, _ := NewKeyring(map[int][]byte{2: key2}, 2)
	if _, err := only2.Open(id, sealed); err == nil {
		t.Fatal("expected a missing key version error")
	}
	if _, err := NewKeyring(map[int][]byte{1: key1}, 2); err == nil {
		t.Fatal("the active key must exist")
	}
}

func TestPasswordHashing(t *testing.T) {
	ctx := context.Background()
	h := NewHasher(2)
	hash, err := h.Hash(ctx, "correct horse battery")
	if err != nil || !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("got %q, %v", hash, err)
	}
	if ok, err := h.Verify(ctx, hash, "correct horse battery"); err != nil || !ok {
		t.Fatalf("valid password rejected: %v", err)
	}
	if ok, _ := h.Verify(ctx, hash, "wrong"); ok {
		t.Fatal("wrong password accepted")
	}
	if ok, err := h.Verify(ctx, "", "timing-equalisation"); ok || err != nil {
		t.Fatal("an unknown account must never verify, not even with the dummy password")
	}
	for _, bad := range []string{"x", "$2b$10$abc", "$argon2id$v=19$m=99999999,t=2,p=1$AAAA$AAAA", "$argon2id$v=19$m=19456,t=2,p=1$!!$AAAA"} {
		if ok, err := h.Verify(ctx, bad, "x"); ok || err == nil {
			t.Errorf("accepted malformed hash %q", bad)
		}
	}
}
