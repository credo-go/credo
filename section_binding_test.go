package credo_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
	"github.com/credo-go/credo/testutil"
)

// limitsConfig is a section type that validates itself.
type limitsConfig struct {
	RPS int
}

func (l limitsConfig) Validate() error {
	if l.RPS <= 0 {
		return errors.New("rps must be positive")
	}
	return nil
}

var limitsSection = config.NewSection[limitsConfig]("limits")

// limitsService consumes the bound section, as a business service would.
type limitsService struct{ cfg limitsConfig }

func newLimitsService(cfg limitsConfig) *limitsService { return &limitsService{cfg: cfg} }

// sectionApp builds an App over doc with the section bound through Provide
// and a service that depends on it.
func sectionApp(t *testing.T, doc string) *credo.App {
	t.Helper()
	rc, err := config.LoadBytes([]byte(doc), config.FormatJSON, config.WithoutProcessEnv(), config.WithoutDotenv())
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	app := mustNew(t, credo.WithRawConfig(rc))
	app.Provide(limitsSection.Decode)
	app.Provide(newLimitsService)
	return app
}

func TestSection_ProvideDecode(t *testing.T) {
	t.Run("resolves the decoded section", func(t *testing.T) {
		app := sectionApp(t, `{"limits":{"rps":50}}`)
		svc := app.MustResolve[*limitsService]()
		if svc.cfg.RPS != 50 {
			t.Errorf("RPS = %d, want 50", svc.cfg.RPS)
		}
	})

	for _, tt := range []struct{ name, doc, part string }{
		{name: "missing section", doc: `{}`, part: "not found"},
		{name: "invalid section", doc: `{"limits":{"rps":0}}`, part: "rps must be positive"},
		{name: "undecodable section", doc: `{"limits":{"rps":1,"burst":2}}`, part: `unknown key "limits.burst"`},
	} {
		t.Run(tt.name+" fails its constructor", func(t *testing.T) {
			app := sectionApp(t, tt.doc)
			_, err := app.Resolve[*limitsService]()
			if err == nil {
				t.Fatal("Resolve: expected the section's constructor error, got nil")
			}
			for _, part := range []string{`section "limits"`, tt.part} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("Resolve error %q does not contain %q", err, part)
				}
			}
		})
	}

	t.Run("a second binding of one section type panics", func(t *testing.T) {
		app := mustNew(t)
		app.Provide(limitsSection.Decode)
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("second Provide of one section type: expected a panic")
			}
			if msg := fmt.Sprint(r); !strings.Contains(msg, "limitsConfig") {
				t.Errorf("panic %q does not name the bound type", msg)
			}
		}()
		app.Provide(config.NewSection[limitsConfig]("other_limits").Decode)
	})
}

// TestSection_StartFailsOnInvalidSection pins that a section a started
// component depends on fails the start, naming the key and the error.
func TestSection_StartFailsOnInvalidSection(t *testing.T) {
	rc, err := config.LoadBytes([]byte(`{"limits":{"rps":-1}}`), config.FormatJSON,
		config.WithoutProcessEnv(), config.WithoutDotenv())
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	app := mustNew(t, credo.WithRawConfig(rc))
	app.Provide(limitsSection.Decode)
	app.Provide(func(cfg limitsConfig) *limitsComponent { return &limitsComponent{cfg: cfg} })
	err = app.Start(t.Context())
	t.Cleanup(func() { _ = app.Shutdown(t.Context()) })
	if err == nil {
		t.Fatal("Start: expected the section's error, got nil")
	}
	for _, part := range []string{`section "limits"`, "rps must be positive"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("Start error %q does not contain %q", err, part)
		}
	}
}

// TestApp_ConfigExists: the App probes an optional section through the
// descriptor GetConfig reads it with, and the probe decodes nothing.
func TestApp_ConfigExists(t *testing.T) {
	// The limits section is present and fails its validation.
	app := sectionApp(t, `{"limits":{"rps":0}}`)

	tests := []struct {
		name string
		got  bool
		want bool
	}{
		{"the descriptor of a present section", app.ConfigExists(limitsSection), true},
		{"a section declared at the call", app.ConfigExists(config.NewSection[limitsConfig]("limits")), true},
		{"a present leaf", app.ConfigExists(config.NewSection[int]("limits.rps")), true},
		{"a missing section", app.ConfigExists(config.NewSection[limitsConfig]("cache")), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("ConfigExists = %v, want %v", tt.got, tt.want)
			}
		})
	}

	// The probe did not decode: the read that follows reports the invalid
	// section, and the container is still open for it.
	if _, err := app.GetConfig(limitsSection); err == nil || !strings.Contains(err.Error(), "rps must be positive") {
		t.Errorf("GetConfig after ConfigExists = %v, want the validation error", err)
	}
}

// TestApp_ZeroSectionPanics: a Section declared without config.NewSection is
// not a section. The App's readers panic with it, naming the method, the type
// and NewSection; bound through Provide, the panic is the binding's
// *credo.PanicError, returned by Resolve.
func TestApp_ZeroSectionPanics(t *testing.T) {
	var zero config.Section[limitsConfig]
	app := sectionApp(t, `{"limits":{"rps":5}}`)
	for _, tt := range []struct {
		name   string
		call   func()
		method string
	}{
		{"GetConfig", func() { _, _ = app.GetConfig(zero) }, "Section.Decode"},
		{"MustGetConfig", func() { _ = app.MustGetConfig(zero) }, "Section.Decode"},
		{"ConfigExists", func() { _ = app.ConfigExists(zero) }, "Section.Exists"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			msg := mustPanicMessage(t, tt.call)
			for _, part := range []string{tt.method, "zero config.Section[credo_test.limitsConfig]", "config.NewSection"} {
				if !strings.Contains(msg, part) {
					t.Errorf("panic %q does not contain %q", msg, part)
				}
			}
		})
	}

	t.Run("bound through Provide", func(t *testing.T) {
		app := mustNew(t)
		app.Provide(zero.Decode)
		_, err := app.Resolve[limitsConfig]()
		pe, ok := errors.AsType[*credo.PanicError](err)
		if !ok {
			t.Fatalf("Resolve = %v, want a *credo.PanicError", err)
		}
		if msg := fmt.Sprint(pe.Value); !strings.Contains(msg, "Section.Decode") || !strings.Contains(msg, "config.NewSection") {
			t.Errorf("PanicError value %q does not name Section.Decode and config.NewSection", msg)
		}
	})
}

// TestSection_WithDefault: the App's readers and a Provide binding decode a
// section over its default, and a factory that panics is the binding's
// *credo.PanicError.
func TestSection_WithDefault(t *testing.T) {
	defaulted := config.NewSection[limitsConfig]("limits").WithDefault(func() limitsConfig {
		return limitsConfig{RPS: 7}
	})

	t.Run("GetConfig and MustGetConfig", func(t *testing.T) {
		app := sectionApp(t, `{"limits":null}`)
		if got, err := app.GetConfig(defaulted); err != nil || got.RPS != 7 {
			t.Errorf("GetConfig = %+v, %v; want the default RPS 7", got, err)
		}
		if got := app.MustGetConfig(defaulted); got.RPS != 7 {
			t.Errorf("MustGetConfig = %+v, want the default RPS 7", got)
		}
	})

	t.Run("bound through Provide", func(t *testing.T) {
		rc, err := config.LoadBytes([]byte(`{"limits":{}}`), config.FormatJSON, config.WithoutProcessEnv(), config.WithoutDotenv())
		if err != nil {
			t.Fatalf("LoadBytes: %v", err)
		}
		app := mustNew(t, credo.WithRawConfig(rc))
		app.Provide(defaulted.Decode)
		if got, err := app.Resolve[limitsConfig](); err != nil || got.RPS != 7 {
			t.Errorf("Resolve = %+v, %v; want the default RPS 7", got, err)
		}
	})

	t.Run("a panicking factory", func(t *testing.T) {
		exploding := config.NewSection[limitsConfig]("limits").WithDefault(func() limitsConfig {
			panic("factory exploded")
		})
		app := mustNew(t)
		app.Provide(exploding.Decode)
		_, err := app.Resolve[limitsConfig]()
		pe, ok := errors.AsType[*credo.PanicError](err)
		if !ok {
			t.Fatalf("Resolve = %v, want a *credo.PanicError", err)
		}
		if msg := fmt.Sprint(pe.Value); msg != "factory exploded" {
			t.Errorf("PanicError value = %q, want the factory's panic", msg)
		}
	})
}

// TestSection_Optional: a missing optional section is its default for the
// App's readers and a Provide binding, and ConfigExists still reports that
// the sources lack it.
func TestSection_Optional(t *testing.T) {
	optional := config.NewSection[limitsConfig]("cache_limits").
		WithDefault(func() limitsConfig { return limitsConfig{RPS: 3} }).
		Optional()
	app := sectionApp(t, `{"limits":{"rps":1}}`)
	if app.ConfigExists(optional) {
		t.Error("ConfigExists of a missing optional section = true, want false")
	}
	if got, err := app.GetConfig(optional); err != nil || got.RPS != 3 {
		t.Errorf("GetConfig = %+v, %v; want the default RPS 3", got, err)
	}
	if got := app.MustGetConfig(optional); got.RPS != 3 {
		t.Errorf("MustGetConfig = %+v, want the default RPS 3", got)
	}
}

// limitsComponent has start work, so the start phase constructs it.
type limitsComponent struct{ cfg limitsConfig }

func (*limitsComponent) Start(context.Context) error { return nil }

// TestSection_TestutilEmptyConfig pins that testutil's empty configuration
// honours the missing-key contract: Exists is false and a decode fails with
// the not-found error a loaded *config.Config returns.
func TestSection_TestutilEmptyConfig(t *testing.T) {
	app := testutil.NewApp(t)
	if app.ConfigExists(limitsSection) {
		t.Error("ConfigExists(limitsSection) = true on the empty configuration")
	}
	_, err := app.GetConfig(limitsSection)
	if err == nil || !strings.Contains(err.Error(), `config: key "limits" not found`) {
		t.Errorf("GetConfig on the empty configuration = %v, want the not-found error", err)
	}
}
