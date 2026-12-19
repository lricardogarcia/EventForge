package http

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/lricardogarcia/EventForge/internal/application/queries"
	"github.com/lricardogarcia/EventForge/internal/domain"
	"github.com/lricardogarcia/EventForge/internal/platform/logger"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id"`
	Details   map[string]any `json:"details,omitempty"`
}

func (s *server) writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		s.Log.DebugContext(r.Context(), "response not written", "error", err)
	}
}

func (s *server) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, details map[string]any) {
	s.writeJSON(w, r, status, errorBody{errorDetail{Code: code, Message: msg, RequestID: logger.RequestID(r.Context()), Details: details}})
}

// fail maps application errors onto status codes. Unknown errors are logged and
// reported without detail.
func (s *server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		validation *domain.ValidationError
		conflict   *domain.ConflictError
		malformed  *malformedError
		tooLarge   *http.MaxBytesError
	)
	switch {
	case errors.As(err, &tooLarge):
		s.writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "the request body exceeds the size limit", map[string]any{"limit_bytes": tooLarge.Limit})
	case errors.As(err, &malformed):
		s.writeError(w, r, http.StatusBadRequest, malformed.code, malformed.msg, nil)
	case errors.As(err, &validation):
		s.writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", validation.Error(), map[string]any{"field": validation.Field, "reason": validation.Message})
	case errors.As(err, &conflict):
		s.writeError(w, r, http.StatusConflict, conflict.Code, conflict.Message, nil)
	case errors.Is(err, domain.ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", `Bearer realm="eventforge"`)
		s.writeError(w, r, http.StatusUnauthorized, "unauthenticated", "valid credentials are required", nil)
	case errors.Is(err, domain.ErrForbidden):
		s.writeError(w, r, http.StatusForbidden, "forbidden", "your role or key scope does not allow this action", nil)
	case errors.Is(err, domain.ErrNotFound):
		s.writeError(w, r, http.StatusNotFound, "not_found", "the requested resource does not exist", nil)
	case errors.Is(err, domain.ErrRateLimited):
		w.Header().Set("Retry-After", "1")
		s.writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many requests; retry later", nil)
	case errors.Is(err, domain.ErrUnavailable), r.Context().Err() != nil:
		s.Log.WarnContext(r.Context(), "dependency unavailable", "error", err)
		w.Header().Set("Retry-After", "2")
		s.writeError(w, r, http.StatusServiceUnavailable, "unavailable", "the request was not confirmed; retry with the same Idempotency-Key", nil)
	default:
		s.Log.ErrorContext(r.Context(), "unexpected error", "error", err)
		s.writeError(w, r, http.StatusInternalServerError, "internal", "an unexpected error occurred", nil)
	}
}

// malformedError is a request that cannot be parsed at all.
type malformedError struct{ code, msg string }

func (e *malformedError) Error() string { return e.msg }

// decode strictly parses a JSON body: unknown fields and trailing data are
// rejected so that typos never pass silently.
func decode(r *http.Request, v any) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return &malformedError{"unsupported_content_type", "Content-Type must be application/json"}
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) && typeErr.Field != "" {
			return &malformedError{"malformed_json", "field " + typeErr.Field + " has the wrong type"}
		}
		return &malformedError{"malformed_json", "the body is not valid JSON or contains unknown fields"}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return &malformedError{"malformed_json", "the body must contain a single JSON object"}
	}
	return nil
}

// pathID parses a UUID path parameter. A malformed identifier cannot name
// anything, so it is simply not found.
func pathID(r *http.Request, name string) (uuid.UUID, error) {
	raw := chi.URLParam(r, name)
	id, err := uuid.Parse(raw)
	if err != nil || len(raw) != 36 {
		return uuid.Nil, domain.ErrNotFound
	}
	return id, nil
}

// pathIDs parses two parameters.
func pathIDs(r *http.Request, a, b string) (uuid.UUID, uuid.UUID, error) {
	x, err := pathID(r, a)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	y, err := pathID(r, b)
	return x, y, err
}

func pageOf(r *http.Request) (queries.Page, error) {
	p := queries.Page{Limit: queries.DefaultLimit}
	q := r.URL.Query()
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > queries.MaxLimit {
			return p, domain.Invalid("limit", "must be between 1 and %d", queries.MaxLimit)
		}
		p.Limit = n
	}
	after, err := queries.DecodeCursor(q.Get("cursor"))
	p.After = after
	return p, err
}

func queryTime(r *http.Request, name string) (*time.Time, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, domain.Invalid(name, "must be an RFC 3339 timestamp")
	}
	return &t, nil
}

func queryID(r *http.Request, name string) (*uuid.UUID, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, domain.Invalid(name, "must be a UUID")
	}
	return &id, nil
}
