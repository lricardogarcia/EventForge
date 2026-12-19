package commands

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/domain/auth"
	"github.com/lricardogarcia/EventForge/internal/domain/organizations"
)

// AuthStore persists accounts, sessions and login throttles.
type AuthStore interface {
	UserByEmail(ctx context.Context, email string) (auth.User, error)
	UserOrganizations(ctx context.Context, userID uuid.UUID) ([]organizations.Organization, error)
	CreateSession(ctx context.Context, s auth.Session, tokenHash []byte, audit []organizations.AuditEntry) error
	// SessionByToken returns a live session and refreshes its idle timer.
	SessionByToken(ctx context.Context, tokenHash []byte, idle time.Duration) (auth.Session, error)
	RevokeSession(ctx context.Context, tokenHash []byte, audit []organizations.AuditEntry) error
	// CountLoginAttempt atomically adds one attempt to a bucket and returns the
	// number of attempts in the current window.
	CountLoginAttempt(ctx context.Context, bucket string, window time.Duration) (int, error)
	ForgiveLoginAttempt(ctx context.Context, bucket string, reset bool) error
	APIKeyByHash(ctx context.Context, hash []byte) (auth.APIKey, error)
	AppendAudit(ctx context.Context, entries ...organizations.AuditEntry) error
}

// PasswordHasher verifies passwords. An empty hash must take as long as a real one.
type PasswordHasher interface {
	Verify(ctx context.Context, hash, password string) (bool, error)
}

// Login throttling limits per window.
const (
	loginWindow       = 15 * time.Minute
	loginPerPair      = 5 // same address and same client IP
	loginPerIP        = 50
	loginPerAccount   = 100
	tokenBucketPrefix = 12
)

// Auth authenticates users and API keys.
type Auth struct {
	Store      AuthStore
	Hasher     PasswordHasher
	Now        func() time.Time
	SessionTTL time.Duration
	IdleTTL    time.Duration
}

// LoginInput carries one login request.
type LoginInput struct {
	Email, Password string
	ClientIP        string
	PreviousToken   string // session presented by the browser, revoked on success
	RequestID       string
}

// Login verifies credentials and opens a brand new session. Every failure looks
// the same to the caller.
func (a Auth) Login(ctx context.Context, in LoginInput) (string, auth.Session, error) {
	email, emailErr := auth.NormalizeEmail(in.Email)
	if emailErr != nil || len(in.Password) > auth.MaxPasswordLength {
		email, in.Password = "invalid", ""
	}
	account := hex.EncodeToString(auth.HashToken(email))[:tokenBucketPrefix*2]
	pair := "pair:" + account + ":" + in.ClientIP
	buckets := []struct {
		name  string
		limit int
	}{{pair, loginPerPair}, {"ip:" + in.ClientIP, loginPerIP}, {"account:" + account, loginPerAccount}}
	// Attempts are counted before verification: parallel guesses cannot slip
	// through between a check and an update.
	for _, b := range buckets {
		n, err := a.Store.CountLoginAttempt(ctx, b.name, loginWindow)
		if err != nil {
			return "", auth.Session{}, err
		}
		if n > b.limit {
			return "", auth.Session{}, domain.ErrRateLimited
		}
	}

	user, err := a.Store.UserByEmail(ctx, email)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return "", auth.Session{}, err
	}
	ok, err := a.Hasher.Verify(ctx, user.PasswordHash, in.Password)
	if err != nil {
		return "", auth.Session{}, errors.Join(domain.ErrUnavailable, err)
	}
	var orgs []organizations.Organization
	if user.ID != uuid.Nil {
		if orgs, err = a.Store.UserOrganizations(ctx, user.ID); err != nil {
			return "", auth.Session{}, err
		}
	}
	if !ok || !user.Active {
		entry := organizations.AuditEntry{
			ActorType: "anonymous", ActorLabel: auth.MaskEmail(email), Action: "auth.login_failed",
			ResourceType: "user", ResourceID: user.ID, RequestID: in.RequestID,
		}
		if err := a.Store.AppendAudit(ctx, perOrganization(entry, orgs)...); err != nil {
			return "", auth.Session{}, err
		}
		return "", auth.Session{}, domain.ErrUnauthenticated
	}
	for i, b := range buckets {
		if err := a.Store.ForgiveLoginAttempt(ctx, b.name, i == 0); err != nil {
			return "", auth.Session{}, err
		}
	}

	if in.PreviousToken != "" {
		if err := a.Store.RevokeSession(ctx, auth.HashToken(in.PreviousToken), nil); err != nil && !errors.Is(err, domain.ErrNotFound) {
			return "", auth.Session{}, err
		}
	}
	token := auth.NewOpaqueToken()
	user.PasswordHash = ""
	session := auth.Session{User: user, ExpiresAt: a.Now().Add(a.SessionTTL)}
	entry := application.Principal{Session: &session, RequestID: in.RequestID}.Audit(uuid.Nil, "auth.login", "user", user.ID, nil)
	if err := a.Store.CreateSession(ctx, session, auth.HashToken(token), perOrganization(entry, orgs)); err != nil {
		return "", auth.Session{}, err
	}
	return token, session, nil
}

// perOrganization copies an account-level entry into the audit log of every
// organization the account belongs to.
func perOrganization(e organizations.AuditEntry, orgs []organizations.Organization) []organizations.AuditEntry {
	if len(orgs) == 0 {
		return []organizations.AuditEntry{e}
	}
	out := make([]organizations.AuditEntry, len(orgs))
	for i, o := range orgs {
		out[i] = e
		out[i].OrganizationID = o.ID
	}
	return out
}

// Logout revokes the session behind a token. It is idempotent.
func (a Auth) Logout(ctx context.Context, p application.Principal, token string) error {
	if p.Session == nil {
		return nil
	}
	orgs, err := a.Store.UserOrganizations(ctx, p.Session.User.ID)
	if err != nil {
		return err
	}
	entry := p.Audit(uuid.Nil, "auth.logout", "user", p.Session.User.ID, nil)
	err = a.Store.RevokeSession(ctx, auth.HashToken(token), perOrganization(entry, orgs))
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}

// Session resolves a cookie token.
func (a Auth) Session(ctx context.Context, token string) (auth.Session, error) {
	s, err := a.Store.SessionByToken(ctx, auth.HashToken(token), a.IdleTTL)
	if errors.Is(err, domain.ErrNotFound) {
		return auth.Session{}, domain.ErrUnauthenticated
	}
	return s, err
}

// APIKey resolves a bearer token. Unknown, expired and revoked keys are
// indistinguishable.
func (a Auth) APIKey(ctx context.Context, raw string) (auth.APIKey, error) {
	if !auth.LooksLikeAPIToken(raw) {
		return auth.APIKey{}, domain.ErrUnauthenticated
	}
	k, err := a.Store.APIKeyByHash(ctx, auth.HashToken(raw))
	if errors.Is(err, domain.ErrNotFound) || (err == nil && !k.Usable(a.Now())) {
		return auth.APIKey{}, domain.ErrUnauthenticated
	}
	return k, err
}
