package middleware_test

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/middleware"
)

type rewrittenQuery struct {
	Q string `query:"q"`
}

// A query read before Rewrite — by an earlier PreRouting middleware, or by a
// compression Skipper, which runs before PreRouting — does not hide the
// rewritten query from the handler: QueryParam, QueryValues and BindQuery
// read the query the rule produced, or none when the rule drops it.
func TestRewrite_QueryReadBeforeTheRewriteIsReadAgain(t *testing.T) {
	readQ := func(c *credo.Context) { _ = c.Request().QueryParam("q") }
	readers := []struct {
		name    string
		install func(*credo.App)
	}{
		{"PreRouting middleware", func(app *credo.App) {
			app.PreRouting(func(next credo.Handler) credo.Handler {
				return func(c *credo.Context) error {
					readQ(c)
					return next(c)
				}
			})
		}},
		{"compression Skipper", func(app *credo.App) {
			app.UseCompress(credo.CompressConfig{Skipper: func(c *credo.Context) bool {
				readQ(c)
				return false
			}})
		}},
	}
	rules := []struct {
		name string
		to   string
		want string
	}{
		{"rule rewrites the query", "/new?q=new", `param="new" values=[new] bound="new"`},
		{"rule drops the query", "/new", `param="" values=[] bound=""`},
	}
	for _, reader := range readers {
		for _, rule := range rules {
			t.Run(reader.name+"/"+rule.name, func(t *testing.T) {
				app := mustNew(t)
				reader.install(app)
				app.PreRouting(middleware.Rewrite(middleware.RewriteConfig{Rules: []middleware.RewriteRule{
					{From: "/old", To: rule.to},
				}}))
				app.GET("/new", func(c *credo.Context) error {
					req := c.Request()
					var bound rewrittenQuery
					if err := req.BindQuery(&bound); err != nil {
						return err
					}
					return c.Response().Text(200, fmt.Sprintf("param=%q values=%v bound=%q",
						req.QueryParam("q"), req.QueryValues("q"), bound.Q))
				})

				w := httptest.NewRecorder()
				app.ServeHTTP(w, httptest.NewRequest("GET", "/old?q=old", nil))
				if w.Code != 200 {
					t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
				}
				if got := strings.TrimSpace(w.Body.String()); got != rule.want {
					t.Errorf("handler read %s, want %s", got, rule.want)
				}
			})
		}
	}
}
