package observability_test

// The code of the testing guide (docs/guides/testing.md, "A Trace in a
// Test"). The guide's code block is copied from the declaration here; a
// change to one is made in both.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/observability"
	"github.com/credo-go/credo/observability/observabilitytest"
	"github.com/credo-go/credo/testutil"
)

// guideModule stands for the guide's invoice module.
type guideModule struct{}

func (guideModule) Services(app *credo.App) { app.Provide(newOrderService) }

func (guideModule) Handlers(app *credo.App) {
	orders := app.MustResolve[*orderService]()
	app.GET("/customers/{email}/invoices", func(c *credo.Context) error {
		orders.Place(c.Context())
		return c.Response().NoContent(http.StatusNoContent)
	})
}

func TestInvoices_TraceHoldsNoAddress(t *testing.T) {
	rec := observabilitytest.NewRecorder()
	app := testutil.NewApp(t, testutil.WithModules(
		observability.New(observability.Config{Traces: observability.TracesConfig{Processor: rec}}),
		guideModule{},
	))

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/customers/ada@example.com/invoices", nil)
	app.ServeHTTP(httptest.NewRecorder(), r)

	request := rec.Span(t, "GET /customers/{email}/invoices")
	if child := rec.Spans()[0]; child.Parent().SpanID() != request.SpanContext().SpanID() {
		t.Errorf("the span %q is not a child of the request's", child.Name())
	}
	rec.AssertNotHas(t, "ada@example.com")
}
