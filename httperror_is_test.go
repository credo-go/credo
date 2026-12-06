package credo_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/credo-go/credo"
)

// TestHTTPError_IsItsSentinel checks the comparison the sentinels' godoc
// promises: a copy derived from a sentinel with a With method, wrapped or
// not, matches it with errors.Is, and so does an equal error built with
// NewHTTPError, while an error with another status or another code does not.
func TestHTTPError_IsItsSentinel(t *testing.T) {
	sentinels := []struct {
		name string
		err  *credo.HTTPError
	}{
		{"ErrNotFound", credo.ErrNotFound},
		{"ErrMethodNotAllowed", credo.ErrMethodNotAllowed},
		{"ErrBadRequest", credo.ErrBadRequest},
		{"ErrUnauthorized", credo.ErrUnauthorized},
		{"ErrForbidden", credo.ErrForbidden},
		{"ErrInternalServerError", credo.ErrInternalServerError},
		{"ErrConflict", credo.ErrConflict},
		{"ErrUnprocessableEntity", credo.ErrUnprocessableEntity},
		{"ErrUnsupportedMediaType", credo.ErrUnsupportedMediaType},
	}
	cause := errors.New("upstream")
	for _, s := range sentinels {
		copies := map[string]error{
			"WithInternal":      s.err.WithInternal(cause),
			"WithMessage":       s.err.WithMessage("Try again later."),
			"WithMessageKey":    s.err.WithMessageKey("errors.retry"),
			"WithDetails":       s.err.WithDetails(map[string]string{"id": "42"}),
			"wrapped copy":      fmt.Errorf("load invoice: %w", s.err.WithInternal(cause)),
			"NewHTTPError":      credo.NewHTTPError(s.err.Status),
			"explicit code":     credo.NewHTTPError(s.err.Status, s.err.Code),
			"empty Code":        &credo.HTTPError{Status: s.err.Status},
			"joined with other": errors.Join(cause, s.err.WithInternal(cause)),
		}
		for name, err := range copies {
			if !errors.Is(err, s.err) {
				t.Errorf("errors.Is(%s %s, %s) = false, want true", s.name, name, s.name)
			}
		}
		if !errors.Is(s.err, &credo.HTTPError{Status: s.err.Status}) {
			t.Errorf("errors.Is(%s, HTTPError{Status: %d}) = false: the empty Code is the status's default", s.name, s.err.Status)
		}
		if !errors.Is(s.err.WithInternal(cause), cause) {
			t.Errorf("errors.Is(%s.WithInternal(cause), cause) = false: the internal error is still in the chain", s.name)
		}
	}

	others := []struct {
		name string
		err  error
	}{
		{"another code", credo.NewHTTPError(http.StatusNotFound, "user_not_found")},
		{"another status", credo.NewHTTPError(http.StatusGone)},
		{"same code, another status", credo.NewHTTPError(http.StatusGone, "not_found")},
		{"another sentinel", credo.ErrForbidden.WithInternal(cause)},
		{"no HTTPError", cause},
	}
	for _, o := range others {
		if errors.Is(o.err, credo.ErrNotFound) {
			t.Errorf("errors.Is(%s, ErrNotFound) = true, want false", o.name)
		}
	}
	var nilTarget *credo.HTTPError
	if errors.Is(credo.ErrNotFound, nilTarget) {
		t.Error("errors.Is(ErrNotFound, (*HTTPError)(nil)) = true, want false")
	}
}

// TestRequireUser_IsErrUnauthorized checks that the 401 RequireUser returns
// is ErrUnauthorized to errors.Is, with ErrUserMissing as its cause.
func TestRequireUser_IsErrUnauthorized(t *testing.T) {
	c := credo.NewContext(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	_, err := c.RequireUser[string]()
	if !errors.Is(err, credo.ErrUnauthorized) {
		t.Errorf("errors.Is(RequireUser error, ErrUnauthorized) = false; err = %v", err)
	}
	if !errors.Is(err, credo.ErrUserMissing) {
		t.Errorf("errors.Is(RequireUser error, ErrUserMissing) = false; err = %v", err)
	}
}
