package credo_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/config"
)

func TestNew_ZeroConfig(t *testing.T) {
	// Zero-config: New() without arguments uses defaults.
	app, err := credo.New()
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	if app == nil {
		t.Fatal("New() returned nil")
	}
	if got := app.State(); got != "building" {
		t.Errorf("State() = %q, want %q", got, "building")
	}
}

func TestNew_WithRawConfig_BypassesAutoLoad(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("server: ["), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	t.Chdir(dir)

	if _, err := credo.New(); err == nil {
		t.Fatal("New() should auto-load config.yaml and fail on invalid syntax")
	}

	rc := newServerConfigRC(map[string]any{})
	app, err := credo.New(credo.WithRawConfig(rc))
	if err != nil {
		t.Fatalf("New(WithRawConfig) should bypass auto-load, got: %v", err)
	}

	mustFinalize(t, app)
	resolved, err := app.Resolve[credo.RawConfig]()
	if err != nil {
		t.Fatalf("Resolve[RawConfig]: %v", err)
	}
	if resolved != rc {
		t.Fatal("resolved RawConfig should be the explicit instance passed to WithRawConfig")
	}
}

func TestNew_WithAddr(t *testing.T) {
	app, err := credo.New(credo.WithAddr("127.0.0.1", 9090))
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	if app == nil {
		t.Fatal("New() returned nil")
	}
	if got := app.State(); got != "building" {
		t.Errorf("State() = %q, want %q", got, "building")
	}
}

func TestNew_InvalidConfig_NegativeReadTimeout(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"read_timeout": -1 * time.Second})
	_, err := credo.New(credo.WithRawConfig(rc))
	if err == nil {
		t.Fatal("expected error for negative ReadTimeout")
	}
}

func TestNew_InvalidConfig_NegativeWriteTimeout(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"write_timeout": -1 * time.Second})
	_, err := credo.New(credo.WithRawConfig(rc))
	if err == nil {
		t.Fatal("expected error for negative WriteTimeout")
	}
}

func TestNew_InvalidConfig_NegativeIdleTimeout(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"idle_timeout": -1 * time.Second})
	_, err := credo.New(credo.WithRawConfig(rc))
	if err == nil {
		t.Fatal("expected error for negative IdleTimeout")
	}
}

func TestNew_InvalidConfig_NegativeReadHeaderTimeout(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"read_header_timeout": -1 * time.Second})
	_, err := credo.New(credo.WithRawConfig(rc))
	if err == nil {
		t.Fatal("expected error for negative ReadHeaderTimeout")
	}
}

func TestNew_InvalidConfig_NegativePort(t *testing.T) {
	_, err := credo.New(credo.WithAddr("", -1))
	if err == nil {
		t.Fatal("expected error for negative port")
	}
}

func TestNew_InvalidConfig_PortTooHigh(t *testing.T) {
	_, err := credo.New(credo.WithAddr("", 70000))
	if err == nil {
		t.Fatal("expected error for port > 65535")
	}
}

func TestNew_InvalidConfig_NegativeMaxHeaderBytes(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"max_header_bytes": -1})
	_, err := credo.New(credo.WithRawConfig(rc))
	if err == nil {
		t.Fatal("expected error for negative MaxHeaderBytes")
	}
}

func TestNew_ValidConfig_BoundaryPort(t *testing.T) {
	// Port 0 and 65535 should both be valid.
	for _, port := range []int{0, 1, 65535} {
		app, err := credo.New(credo.WithAddr("", port))
		if err != nil {
			t.Errorf("New() with port %d error: %v", port, err)
		}
		if app == nil {
			t.Errorf("New() with port %d returned nil", port)
		}
	}
}

func TestNew_InvalidTrustedProxiesOption(t *testing.T) {
	_, err := credo.New(credo.WithTrustedProxies("not-cidr"))
	if err == nil {
		t.Fatal("expected error for invalid trusted proxy CIDR")
	}
}

func TestNew_InvalidTrustedProxiesConfig(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"trusted_proxies": []string{"not-cidr"}})
	_, err := credo.New(credo.WithRawConfig(rc))
	if err == nil {
		t.Fatal("expected error for invalid trusted proxy CIDR")
	}
}

func TestNew_TrustedProxiesConfig(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"trusted_proxies": []string{"10.0.0.0/8"}})
	app := mustNew(t, credo.WithRawConfig(rc))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, ctx.Request().RealIP())
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	app.ServeHTTP(w, r)

	if got := w.Body.String(); got != "203.0.113.10" {
		t.Fatalf("RealIP() = %q, want 203.0.113.10", got)
	}
}

func TestNew_TrustedProxiesOptionOverridesConfig(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"trusted_proxies": []string{"192.0.2.0/24"}})
	app := mustNew(t, credo.WithRawConfig(rc), credo.WithTrustedProxies("10.0.0.0/8"))
	app.GET("/", func(ctx *credo.Context) error {
		return ctx.Response().Text(http.StatusOK, ctx.Request().RealIP())
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.10")
	app.ServeHTTP(w, r)

	if got := w.Body.String(); got != "203.0.113.10" {
		t.Fatalf("RealIP() = %q, want 203.0.113.10", got)
	}
}

// serverConfigRC is a RawConfig that populates a struct from a map when
// the "server" key is requested. It matches struct field tags ("credo:...")
// against map keys via reflection.
type serverConfigRC struct {
	fields map[string]any
}

// newServerConfigRC creates a RawConfig that returns the given map of
// server settings when Unmarshal("server", &dst) is called.
func newServerConfigRC(fields map[string]any) *serverConfigRC {
	return &serverConfigRC{fields: fields}
}

func (s *serverConfigRC) Unmarshal(key string, dst any) error {
	if key != "server" {
		return fmt.Errorf("key %q not found", key)
	}
	// Use reflection to set fields on the destination struct based on "credo" tags.
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return fmt.Errorf("dst must be a non-nil pointer")
	}
	rv = rv.Elem()
	if rv.Kind() != reflect.Struct {
		return fmt.Errorf("dst must point to a struct")
	}
	rt := rv.Type()
	for i := range rt.NumField() {
		tag := rt.Field(i).Tag.Get("credo")
		if tag == "" {
			continue
		}
		if val, ok := s.fields[tag]; ok {
			fv := rv.Field(i)
			if fv.CanSet() {
				fv.Set(reflect.ValueOf(val).Convert(fv.Type()))
			}
		}
	}
	return nil
}

func (s *serverConfigRC) Exists(key string) bool {
	return key == "server"
}

func TestApp_GetConfig(t *testing.T) {
	data := []byte(`{"app":{"name":"acme","debug":true},"server":{"port":8080}}`)
	rc, err := config.LoadBytes(data, config.FormatJSON, config.WithPrefix("NOTSET_"))
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	app := mustNew(t, credo.WithRawConfig(rc))

	type appCfg struct {
		Name  string `credo:"name"`
		Debug bool   `credo:"debug"`
	}

	t.Run("descriptor infers the type", func(t *testing.T) {
		section := config.NewSection[appCfg]("app")
		got, err := app.GetConfig(section)
		if err != nil {
			t.Fatalf("GetConfig(section): %v", err)
		}
		if got.Name != "acme" || !got.Debug {
			t.Errorf("GetConfig(section) = %+v, want {Name:acme Debug:true}", got)
		}
	})

	t.Run("literal key compiles", func(t *testing.T) {
		got, err := app.GetConfig(config.NewSection[appCfg]("app"))
		if err != nil {
			t.Fatalf("GetConfig[appCfg]: %v", err)
		}
		if got.Name != "acme" || !got.Debug {
			t.Errorf("GetConfig[appCfg] = %+v, want {Name:acme Debug:true}", got)
		}
	})

	t.Run("primitive leaf", func(t *testing.T) {
		port, err := app.GetConfig(config.NewSection[int]("server.port"))
		if err != nil {
			t.Fatalf("GetConfig[int]: %v", err)
		}
		if port != 8080 {
			t.Errorf("GetConfig[int](server.port) = %d, want 8080", port)
		}
	})

	t.Run("missing key returns error and zero value", func(t *testing.T) {
		got, err := app.GetConfig(config.NewSection[int]("does.not.exist"))
		if err == nil {
			t.Fatal("expected error for missing key")
		}
		if got != 0 {
			t.Errorf("error path should return zero value, got %d", got)
		}
	})
}

// TestApp_GetConfig_CustomRawConfig proves GetConfig delegates through the
// RawConfig interface, so it works identically for the auto-loaded *config.Config
// and a custom WithRawConfig implementation.
func TestApp_GetConfig_CustomRawConfig(t *testing.T) {
	rc := newServerConfigRC(map[string]any{"port": 8080})
	app := mustNew(t, credo.WithRawConfig(rc))

	type serverCfg struct {
		Port int `credo:"port"`
	}
	got, err := app.GetConfig(config.NewSection[serverCfg]("server"))
	if err != nil {
		t.Fatalf("GetConfig[serverCfg] via custom RawConfig: %v", err)
	}
	if got.Port != 8080 {
		t.Errorf("Port = %d, want 8080", got.Port)
	}
}

func TestApp_MustGetConfig(t *testing.T) {
	data := []byte(`{"server":{"port":8080}}`)
	rc, err := config.LoadBytes(data, config.FormatJSON, config.WithPrefix("NOTSET_"))
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	app := mustNew(t, credo.WithRawConfig(rc))

	if got := app.MustGetConfig(config.NewSection[int]("server.port")); got != 8080 {
		t.Errorf("MustGetConfig[int](server.port) = %d, want 8080", got)
	}

	t.Run("panics naming a missing key", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("MustGetConfig on missing key should panic")
			}
			if msg := fmt.Sprint(r); !strings.Contains(msg, `"missing"`) || !strings.Contains(msg, "not found") {
				t.Errorf("panic %q does not name the missing key", msg)
			}
		}()
		_ = app.MustGetConfig(config.NewSection[int]("missing"))
	})
}

// TestNew_StrictConfigServerSection verifies that the default strict decoding
// covers the framework's own "server" decode — an unknown server.* key or a
// cross-kind value fails New, naming the key path and the opt-in, while
// WithWeakDecoding accepts both — and pins that serverConfig covers every
// documented server.* key, so a fully spelled-out server section still
// constructs.
func TestNew_StrictConfigServerSection(t *testing.T) {
	strictRC := func(t *testing.T, doc string, opts ...config.Option) *config.Config {
		t.Helper()
		opts = append([]config.Option{config.WithoutProcessEnv(), config.WithoutDotenv()}, opts...)
		rc, err := config.LoadBytes([]byte(doc), config.FormatJSON, opts...)
		if err != nil {
			t.Fatalf("LoadBytes: %v", err)
		}
		return rc
	}

	for _, tt := range []struct{ name, doc, path string }{
		{name: "unknown server key", doc: `{"server":{"port":8080,"prot":1}}`, path: `unknown key "server.prot"`},
		{name: "cross-kind server value", doc: `{"server":{"port":true}}`, path: `key "server.port"`},
	} {
		t.Run(tt.name+" fails New", func(t *testing.T) {
			_, err := credo.New(credo.WithRawConfig(strictRC(t, tt.doc)))
			if err == nil {
				t.Fatal("New: expected a strict decoding error, got nil")
			}
			for _, part := range []string{tt.path, "config.WithWeakDecoding()"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("New error %q does not contain %q", err, part)
				}
			}
		})
		t.Run(tt.name+" decodes weakly", func(t *testing.T) {
			if _, err := credo.New(credo.WithRawConfig(strictRC(t, tt.doc, config.WithWeakDecoding()))); err != nil {
				t.Errorf("New under WithWeakDecoding: %v", err)
			}
		})
	}

	t.Run("string override of a typed server key decodes", func(t *testing.T) {
		t.Setenv("CREDO_SERVER__PORT", "9090")
		rc, err := config.LoadBytes([]byte(`{"server":{"port":8080}}`), config.FormatJSON, config.WithoutDotenv())
		if err != nil {
			t.Fatalf("LoadBytes: %v", err)
		}
		app, err := credo.New(credo.WithRawConfig(rc))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if got := app.MustGetConfig(config.NewSection[int]("server.port")); got != 9090 {
			t.Errorf("server.port = %d, want 9090", got)
		}
	})

	t.Run("every documented server key decodes", func(t *testing.T) {
		// Mirrors the server reference table in docs/guides/configuration.md.
		// A key documented there but missing from serverConfig fails this test.
		rc := strictRC(t, `{"server":{
			"host":"127.0.0.1","port":8080,
			"read_timeout":"1s","write_timeout":"1s","idle_timeout":"1s","read_header_timeout":"1s",
			"shutdown_timeout":"1s","reload_timeout":"1s",
			"max_header_bytes":4096,"max_header_value_count":100,"max_body_bytes":1024,
			"redirect_trailing_slash":true,"debug":true,"strict_bodies":true,
			"trusted_proxies":["10.0.0.0/8"],
			"tls":{"cert_file":"","key_file":""}
		}}`)
		if _, err := credo.New(credo.WithRawConfig(rc)); err != nil {
			t.Errorf("New with all documented server keys under strict decoding: %v", err)
		}
	})
}
