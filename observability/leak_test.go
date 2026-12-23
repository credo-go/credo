package observability_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/observability/observabilitytest"
	"github.com/credo-go/credo/testutil"
	"github.com/credo-go/credo/validation"
)

type noteInput struct {
	Text  string `json:"text"`
	Email string `json:"email"`
}

func (in *noteInput) Validate() error {
	return validation.ValidateStruct(in, validation.Field(&in.Email, validation.Length(0, 3)))
}

// callOut makes an outbound request that fails, with the marker in each place
// a caller can put a value.
func callOut(ctx context.Context, tr *observability.Transport) error {
	r, err := http.NewRequestWithContext(ctx, "PUT", "http://plant-outbound:plant-outbound@billing.example/plant-outbound?q=plant-outbound",
		strings.NewReader("plant-outbound"))
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "plant-outbound")
	_ = send(tr.With(roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("plant-outbound") })), r)
	return nil
}

// TestNoClientInputOnSpans plants a value in every place a client or an error
// reaches and checks that no span and no metric has one. An item that adds a
// span adds its place here.
func TestNoClientInputOnSpans(t *testing.T) {
	planted := []string{
		"plant-param", "plant-query", "plant-body", "plant-invalid", "plant-header", "plant-state",
		"plant-method", "plant-unrouted", "plant-error", "plant-panic", "plant-run",
		"plant-outbound",
	}
	synctest.Test(t, func(t *testing.T) {
		rec := observabilitytest.NewRecorder()
		app := testutil.NewApp(t, testutil.WithModules(
			observability.New(observability.Config{ServiceName: "notes", Traces: observability.TracesConfig{
				Processor: rec, PublicEndpoint: true,
			}, Metrics: observability.MetricsConfig{Enabled: true}}),
			parts{
				services: func(app *credo.App) {
					app.Provide(newOrderService)
					app.UseRequestID()
					app.UseAccessLog()
					app.Workers().Scheduled("sync", "@every 1h", func(context.Context) error { return errors.New("plant-run") })
				},
				handlers: func(app *credo.App) {
					s := app.MustResolve[*orderService]()
					tr := app.MustResolve[*observability.Transport]()
					app.POST("/notes/{id}", func(c *credo.Context) error {
						ctx, span := s.tracer.Start(c.Context(), "write note")
						defer span.End()
						if err := callOut(ctx, tr); err != nil {
							return err
						}
						var in noteInput
						if err := c.Request().BindBody(&in); err != nil {
							return err
						}
						credo.Logger(ctx).Info("note", "text", in.Text)
						switch c.Request().QueryParam("then") {
						case "fail":
							return errors.New("plant-error")
						case "panic":
							panic("plant-panic")
						}
						return c.Response().NoContent(http.StatusNoContent)
					})
				},
			}))
		testutil.Start(t, app)

		send := func(method, target, body string, status int) {
			t.Helper()
			r := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Request-ID", "plant-header")
			r.Header.Set("Cookie", "session=plant-header")
			r.Header.Set("Traceparent", callerHeader)
			r.Header.Set("Tracestate", "vendor=plant-state")
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != status {
				t.Errorf("%s %s: status %d, want %d: %s", method, target, w.Code, status, w.Body)
			}
		}
		const note = `{"text": "plant-body"}`
		send("POST", "/notes/plant-param?q=plant-query", note, http.StatusNoContent)
		send("POST", "/notes/plant-param?then=fail", note, http.StatusInternalServerError)
		send("POST", "/notes/plant-param?then=panic", note, http.StatusInternalServerError)
		send("POST", "/notes/plant-param", `{"email": "plant-invalid"}`, http.StatusUnprocessableEntity)
		send("GET", "/plant-unrouted?q=plant-query", "", http.StatusNotFound)
		send("plant-method", "/notes/1", "", http.StatusNotFound)
		time.Sleep(time.Hour + time.Second)
		synctest.Wait()

		if n := len(rec.Spans()); n != 15 { // six requests, four with a child that makes a call, and one run
			t.Errorf("%d spans, want 15", n)
		}
		rec.AssertNotHas(t, planted...)

		body := scrape(t, app, "/metrics")
		if !strings.Contains(body, `http_route="/notes/{id}"`) {
			t.Error("the requests were not measured")
		}
		for _, p := range planted {
			if strings.Contains(body, p) {
				t.Errorf("%q occurs in the metrics", p)
			}
		}
	})
}
