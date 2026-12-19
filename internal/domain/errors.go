// Package domain holds the error vocabulary shared by every EventForge domain
// package. Transport adapters translate these errors; domain code never knows
// about HTTP, SQL or NATS.
package domain

import (
	"errors"
	"fmt"
)

// Sentinel errors. Wrap them with context, compare them with errors.Is.
var (
	ErrNotFound        = errors.New("not found")
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrForbidden       = errors.New("forbidden")
	ErrConflict        = errors.New("conflict")
	ErrRateLimited     = errors.New("rate limited")
	// ErrUnavailable means a dependency failed and nothing was committed, or
	// that the outcome could not be confirmed.
	ErrUnavailable = errors.New("dependency unavailable")
)

// ValidationError reports a rejected field.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

// Invalid builds a ValidationError.
func Invalid(field, format string, args ...any) error {
	return &ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// ConflictError carries a stable machine-readable code for a conflict.
type ConflictError struct {
	Code    string
	Message string
}

func (e *ConflictError) Error() string { return e.Message }

// Is makes every ConflictError match ErrConflict.
func (e *ConflictError) Is(target error) bool { return target == ErrConflict }

// Conflict builds a ConflictError.
func Conflict(code, message string) error { return &ConflictError{Code: code, Message: message} }
