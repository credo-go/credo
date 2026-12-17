package credo_test

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// loggedService is a constructor's value that keeps a *slog.Logger, the
// dependency of code without a context.
type loggedService struct{ log *slog.Logger }

func newLoggedService(log *slog.Logger) *loggedService { return &loggedService{log: log} }

// TestLoggerDependency_BoundOnceByTheApplication: under DI the application
// binds the App's logger once with ProvideValue; a constructor receives that
// logger, and the binding plans no lifecycle work: the App starts and stops
// with no record about it.
func TestLoggerDependency_BoundOnceByTheApplication(t *testing.T) {
	app, out := jsonLogApp(t)
	app.ProvideValue(app.Logger())
	app.Provide(newLoggedService)
	startComponents(t, app)
	if got := app.MustResolve[*loggedService]().log; got != app.Logger() {
		t.Errorf("constructor received %p, want the App's logger %p", got, app.Logger())
	}
	if err := shutdownApp(t, app, 2*time.Second); err != nil {
		t.Fatalf("Shutdown() = %v", err)
	}
	if strings.Contains(out.String(), "slog.Logger") {
		t.Errorf("the logger binding was named in a record:\n%s", out.String())
	}
}

// TestLoggerDependency_NothingIsProducedForAParameter: the framework
// produces no constructor parameter, so a *slog.Logger the application did
// not bind is a missing dependency, which Finalize reports.
func TestLoggerDependency_NothingIsProducedForAParameter(t *testing.T) {
	app := mustNew(t)
	app.Provide(newLoggedService)
	err := app.Finalize()
	if err == nil {
		t.Fatal("Finalize() = nil, want the missing *slog.Logger")
	}
	const want = "di: missing dependency: *credo_test.loggedService → *slog.Logger (not registered); provide *slog.Logger before Finalize"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("Finalize() = %q, want it to contain %q", err, want)
	}
}

// TestLoggerDependency_ConstructorWithoutParametersOfTheFramework: a
// constructor whose parameters are all bindings is built as it is.
func TestLoggerDependency_ConstructorWithoutParametersOfTheFramework(t *testing.T) {
	app := mustNew(t)
	app.Provide(newDISimpleService)
	app.Provide(newDIServiceWithDep)
	mustFinalize(t, app)
	if svc := app.MustResolve[*diServiceWithDep](); svc.Simple == nil || svc.Simple.Value != "hello" {
		t.Errorf("Resolve built %+v, want its dependency", svc)
	}
}
