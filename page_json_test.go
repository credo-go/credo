package credo_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/pagination"
	"github.com/credo-go/credo/testutil"
)

// A Page written with Response.JSON carries the names of its json tags, and
// the response profile reaches its records as it reaches any struct: the
// duration is written as nanoseconds.
func TestResponseJSON_Page(t *testing.T) {
	type job struct {
		ID   int           `json:"id"`
		Took time.Duration `json:"took"`
	}

	app := testutil.NewApp(t)
	app.GET("/jobs", func(c *credo.Context) error {
		page := pagination.NewPage([]job{{ID: 1, Took: 1500 * time.Millisecond}}, 41, 2, 20)
		return c.Response().JSON(http.StatusOK, page)
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/jobs", nil))

	want := `{"records":[{"id":1,"took":1500000000}],"total_count":41,"page":2,"per_page":20,"total_pages":3}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Errorf("got %d %s; want want 200 %s", rec.Code, rec.Body, want)
	}
}
