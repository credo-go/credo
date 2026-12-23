package credo_test

import (
	"encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/testutil"
)

type failingMarshaler struct{}

func (failingMarshaler) MarshalJSON() ([]byte, error) { return nil, errors.New("not today") }

// A body that cannot be encoded is a server error, not an empty 200.
func TestResponse_EncodeFailureBeforeTheFirstByte(t *testing.T) {
	jsonBody := func(v any) credo.Handler {
		return func(c *credo.Context) error { return c.Response().JSON(http.StatusCreated, v) }
	}
	for name, handler := range map[string]credo.Handler{
		"NaN":           jsonBody(map[string]any{"a": "ok", "n": math.NaN()}),
		"invalid UTF-8": jsonBody([]string{"\xff"}),
		"MarshalJSON":   jsonBody(failingMarshaler{}),
		"a channel":     jsonBody(make(chan int)),
		"Render":        func(c *credo.Context) error { return c.Render(http.StatusOK, math.Inf(1)) },
		"XML":           func(c *credo.Context) error { return c.Response().XML(http.StatusOK, map[string]int{"a": 1}) },
	} {
		for renderer, opts := range map[string]credo.ErrorRenderer{"default": nil, "RFC 9457": credo.RFC9457ErrorRenderer()} {
			t.Run(name+"/"+renderer, func(t *testing.T) {
				app := testutil.NewApp(t)
				if opts != nil {
					app.UseErrorRenderer(opts)
				}
				app.GET("/", func(c *credo.Context) error {
					err := handler(c)
					if err == nil || c.Response().Committed() || c.Response().Status() != 0 && c.Response().Status() != http.StatusOK {
						t.Errorf("err = %v, committed = %v, status = %d", err, c.Response().Committed(), c.Response().Status())
					}
					return err
				})
				rec := httptest.NewRecorder()
				app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
				if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "internal_server_error") {
					t.Errorf("answer = %d %q", rec.Code, rec.Body)
				}
				if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "json") {
					t.Errorf("Content-Type = %q", ct)
				}
			})
		}
	}
}

// After the encoder's first piece the status is on the wire: the body is cut
// and the handler still gets the error.
func TestResponse_EncodeFailureInALargeBody(t *testing.T) {
	app := testutil.NewApp(t)
	big := make([]any, 0, 50_001)
	for range 50_000 {
		big = append(big, "0123456789")
	}
	app.GET("/", func(c *credo.Context) error {
		err := c.Response().JSON(http.StatusAccepted, append(big, math.NaN()))
		if err == nil || !c.Response().Committed() || c.Response().Status() != http.StatusAccepted {
			t.Errorf("err = %v, committed = %v, status = %d", err, c.Response().Committed(), c.Response().Status())
		}
		return err
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusAccepted || strings.Contains(rec.Body.String(), "internal_server_error") {
		t.Errorf("status = %d, body ends %q", rec.Code, rec.Body.String()[rec.Body.Len()-40:])
	}
}

// An error whose details cannot be encoded keeps its status and code.
func TestErrorPipeline_UnencodableBody(t *testing.T) {
	for name, renderer := range map[string]credo.ErrorRenderer{
		"default": nil,
		"custom": func(_ *credo.Context, info *credo.ErrorInfo) any {
			return map[string]any{"code": info.Code, "details": info.Details}
		},
	} {
		t.Run(name, func(t *testing.T) {
			app := testutil.NewApp(t)
			if renderer != nil {
				app.UseErrorRenderer(renderer)
			}
			app.GET("/", func(c *credo.Context) error {
				return credo.NewHTTPError(http.StatusBadRequest, "bad_name").
					WithMessage("no \xff").WithDetails(map[string]string{"name": "\xff"})
			})
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			var body credo.ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%d %q: %v", rec.Code, rec.Body, err)
			}
			if rec.Code != http.StatusBadRequest || body.Error.Code != "bad_name" || body.Error.Message != "no \uFFFD" || body.Error.Details != nil {
				t.Errorf("answer = %d %+v", rec.Code, body)
			}
		})
	}
}

func TestResponse_JSONInvalidStatusStillPanics(t *testing.T) {
	app := testutil.NewApp(t)
	app.GET("/", func(c *credo.Context) error { return c.Response().JSON(0, "x") })
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
}

// A nil value encodes to no XML at all; the status asked for is still sent.
func TestResponse_XMLNothingToEncodeKeepsTheStatus(t *testing.T) {
	app := mustNew(t)
	app.GET("/", func(c *credo.Context) error { return c.Response().XML(http.StatusCreated, nil) })
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusCreated || w.Body.Len() != 0 {
		t.Errorf("answer = %d %q, want 201 without a body", w.Code, w.Body)
	}
}

// The answer does not depend on where in the body the fault is, within the held
// 32 KiB; past them the status is out and the body is cut.
func TestResponse_JSONFaultPosition(t *testing.T) {
	for _, tt := range []struct{ before, want int }{
		{0, 500}, {40, 500}, {60, 500}, {1000, 500}, {20_000, 500}, {40_000, 200},
	} {
		app := mustNew(t)
		app.GET("/", func(c *credo.Context) error {
			body := make([]any, 0, tt.before/10+1)
			for range tt.before / 10 {
				body = append(body, "1234567") // ten bytes with the comma
			}
			return c.Response().JSON(http.StatusOK, append(body, math.NaN()))
		})
		// More than one request, so the encoder's buffers come from its pool.
		for range 20 {
			w := httptest.NewRecorder()
			app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
			if w.Code != tt.want {
				t.Fatalf("fault after %d bytes: status = %d, want %d", tt.before, w.Code, tt.want)
			}
		}
	}
}

// A body larger than the held part arrives whole.
func TestResponse_JSONLargeBody(t *testing.T) {
	want := make([]int, 50_000)
	for i := range want {
		want[i] = i
	}
	app := mustNew(t)
	app.GET("/", func(c *credo.Context) error { return c.Response().JSON(http.StatusAccepted, want) })
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	var got []int
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusAccepted || !slices.Equal(got, want) {
		t.Errorf("status %d, %d numbers, error %v", w.Code, len(got), err)
	}
}
