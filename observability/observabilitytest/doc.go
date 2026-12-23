// Package observabilitytest helps to test what an application traces.
//
// A [Recorder] takes the exporter's place: it is the span processor of the
// observability module in a test, and keeps the spans that ended. Beside what
// a test asks of them, [Recorder.AssertNotHas] fails a test when a planted
// value reached one:
//
//	rec := observabilitytest.NewRecorder()
//	app := testutil.NewApp(t, testutil.WithModules(
//		observability.New(observability.Config{
//			Traces: observability.TracesConfig{Processor: rec},
//		}),
//		orders.Module{},
//	))
//	app.ServeHTTP(httptest.NewRecorder(), request)
//	rec.AssertNotHas(t, "ada@example.com")
//
// Maturity: experimental
package observabilitytest
