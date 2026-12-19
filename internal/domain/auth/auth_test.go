package auth

import (
	"strings"
	"testing"
	"time"
)

func TestRoleCapabilityMatrix(t *testing.T) {
	all := []Capability{CapRead, CapReadEvents, CapManageProject, CapReadAudit, CapManageOrg, CapIngest}
	want := map[Role]string{ // one digit per capability above
		RoleOwner:  "111110",
		RoleAdmin:  "111100",
		RoleViewer: "110000",
		Role("x"):  "000000",
	}
	for role, bits := range want {
		for i, c := range all {
			if role.Can(c) != (bits[i] == '1') {
				t.Errorf("%s / %s: got %v", role, c, role.Can(c))
			}
		}
	}
}

func TestAPIKeyPermissions(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Second), now.Add(time.Hour)
	write := APIKey{Scopes: []Scope{ScopeEventsWrite}}
	if !write.Can(CapIngest) || write.Can(CapReadEvents) || write.Can(CapRead) || write.Can(CapManageProject) {
		t.Error("events:write must only allow ingestion")
	}
	read := APIKey{Scopes: []Scope{ScopeEventsRead}}
	if read.Can(CapIngest) || !read.Can(CapReadEvents) || read.Can(CapRead) {
		t.Error("events:read must only allow reading events")
	}
	if !(APIKey{ExpiresAt: &future}).Usable(now) || (APIKey{ExpiresAt: &past}).Usable(now) || (APIKey{ExpiresAt: &now}).Usable(now) || (APIKey{RevokedAt: &past}).Usable(now) {
		t.Error("expiry or revocation is not enforced")
	}
}

func TestTokens(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		raw, prefix := NewAPIToken()
		if !LooksLikeAPIToken(raw) || !strings.HasPrefix(raw, prefix+"_") || seen[raw] {
			t.Fatalf("bad token")
		}
		seen[raw] = true
	}
	for _, bad := range []string{"", "ef_live_", "ef_live_short", "sk_" + strings.Repeat("a", 57)} {
		if LooksLikeAPIToken(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	if len(HashToken("x")) != 32 {
		t.Error("expected a SHA-256 digest")
	}
}

func TestParseScopesAndRoles(t *testing.T) {
	got, err := ParseScopes([]string{"events:write", "events:read", "events:write"})
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range [][]string{nil, {}, {"admin"}, {"events:write", "*"}} {
		if _, err := ParseScopes(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := ParseRole("superuser"); err == nil {
		t.Error("accepted an unknown role")
	}
}

func TestEmailAndPassword(t *testing.T) {
	if e, err := NormalizeEmail("  Owner@Example.COM "); err != nil || e != "owner@example.com" {
		t.Fatalf("got %q, %v", e, err)
	}
	for _, bad := range []string{"", "x", "a@b@c", "Name <a@b.co>", "a b@c.de"} {
		if _, err := NormalizeEmail(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if MaskEmail("owner@example.com") != "o***@example.com" || MaskEmail("x") != "***" {
		t.Error("unexpected mask")
	}
	if ValidatePassword("short") == nil || ValidatePassword(strings.Repeat("a", 257)) == nil || ValidatePassword("long enough passphrase") != nil {
		t.Error("password policy not enforced")
	}
}
