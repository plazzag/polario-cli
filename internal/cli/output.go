package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/plazzag/polario-cli/internal/auth"
	"github.com/plazzag/polario-cli/internal/config"
)

// Exit codes following the Polario CLI I/O contract.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitUsage       = 2
	ExitAuth        = 3
	ExitDomainError = 4
)

// UsageError indicates invalid CLI arguments, flags, or input.
type UsageError struct {
	Err error
}

// Error implements the error interface.
func (e *UsageError) Error() string {
	if e == nil || e.Err == nil {
		return "usage error"
	}
	return e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *UsageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// NewUsageError wraps err as a UsageError.
func NewUsageError(err error) error {
	if err == nil {
		return nil
	}
	return &UsageError{Err: err}
}

// AuthError indicates missing, invalid, or expired authentication.
type AuthError struct {
	Err error
}

// Error implements the error interface.
func (e *AuthError) Error() string {
	if e == nil || e.Err == nil {
		return "authentication error"
	}
	return e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *AuthError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// NewAuthError wraps err as an AuthError.
func NewAuthError(err error) error {
	if err == nil {
		return nil
	}
	return &AuthError{Err: err}
}

// DomainError indicates an MCP tool error (IsError: true) or API 4xx domain error.
type DomainError struct {
	Err error
}

// Error implements the error interface.
func (e *DomainError) Error() string {
	if e == nil || e.Err == nil {
		return "domain error"
	}
	return e.Err.Error()
}

// Unwrap returns the underlying error.
func (e *DomainError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// NewDomainError wraps err as a DomainError.
func NewDomainError(err error) error {
	if err == nil {
		return nil
	}
	return &DomainError{Err: err}
}

// ExitCodeForError maps an error to its corresponding CLI exit code.
func ExitCodeForError(err error) int {
	if err == nil {
		return ExitOK
	}

	var usageErr *UsageError
	if errors.As(err, &usageErr) {
		return ExitUsage
	}

	var authErr *AuthError
	if errors.As(err, &authErr) ||
		errors.Is(err, config.ErrNotLoggedIn) ||
		errors.Is(err, auth.ErrAuthExpired) {
		return ExitAuth
	}

	var domainErr *DomainError
	if errors.As(err, &domainErr) {
		return ExitDomainError
	}

	return ExitError
}

// WriteJSON encodes v as 2-space indented JSON without HTML escaping.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// WriteTable writes headers and rows aligned via text/tabwriter.
func WriteTable(w io.Writer, headers []string, rows [][]string) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if len(headers) > 0 {
		if _, err := fmt.Fprintln(tw, strings.Join(headers, "\t")); err != nil {
			return err
		}
	}
	for _, row := range rows {
		if _, err := fmt.Fprintln(tw, strings.Join(row, "\t")); err != nil {
			return err
		}
	}
	return tw.Flush()
}
