package credo_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/validation"
)

type limitNode struct {
	Name     string      `json:"name"`
	Children []limitNode `json:"children"`
}

func (n *limitNode) Validate() error {
	return validation.ValidateStruct(n,
		validation.Field(&n.Name, validation.Required[string]()),
		validation.Field(&n.Children))
}

// The response to a refused body does not grow with the number of mistakes
// in it, in the default envelope and in RFC 9457's.
func TestBindBody_ViolationLimit(t *testing.T) {
	for _, rfc := range []bool{false, true} {
		app := mustNew(t)
		if rfc {
			app.UseErrorRenderer(credo.RFC9457ErrorRenderer())
		}
		app.POST("/", func(c *credo.Context) error { return c.Request().BindBody(new(limitNode)) })

		body := `{"name":"root","children":[` + strings.Repeat(`{},`, 50_000) + `{}]}`
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("rfc9457=%v: status = %d, want 422: %.200s", rfc, rec.Code, rec.Body)
		}
		if n := rec.Body.Len(); n > 16<<10 {
			t.Errorf("rfc9457=%v: body is %d bytes, want it bounded", rfc, n)
		}
		if got := rec.Body.String(); strings.Count(got, `"too_many_violations"`) != 1 || strings.Count(got, `"required"`) != 100 {
			t.Errorf("rfc9457=%v: body = %.300s, want 100 violations and the closing entry", rfc, got)
		}
	}
}
