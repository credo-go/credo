package config_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/credo-go/credo/config"
)

type httpClient struct {
	Timeout time.Duration
	Retries int
	Origins []string
	Headers map[string]string
	Inner   httpClientInner
	Proxy   *string
}

type httpClientInner struct {
	A int
	B int
}

func defaultHTTPClient() httpClient {
	return httpClient{
		Timeout: 30 * time.Second,
		Retries: 3,
		Origins: []string{"a", "b"},
		Headers: map[string]string{"default": "1"},
		Inner:   httpClientInner{A: 1, B: 2},
		Proxy:   new("proxy"),
	}
}

var clientSection = config.NewSection[httpClient]("client").WithDefault(defaultHTTPClient)

// TestSection_WithDefault_Semantics pins what a source means over a
// section's default: the decoder is the one a file over a lower file is
// read with, so an absent field keeps the default, an explicit zero is a
// value, a slice replaces, a map merges, a nested struct merges field by
// field, and a null names no value.
func TestSection_WithDefault_Semantics(t *testing.T) {
	def := defaultHTTPClient()
	with := func(edit func(*httpClient)) httpClient {
		v := defaultHTTPClient()
		edit(&v)
		return v
	}
	for _, tt := range []struct {
		name string
		doc  string
		env  map[string]string
		want httpClient
	}{
		{"an absent field keeps the default", "client:\n  retries: 5\n",
			nil, with(func(v *httpClient) { v.Retries = 5 })},
		{"an explicit zero is a value", "client:\n  retries: 0\n  timeout: 0s\n",
			nil, with(func(v *httpClient) { v.Retries, v.Timeout = 0, 0 })},
		{"a shorter slice replaces", "client:\n  origins: [x]\n",
			nil, with(func(v *httpClient) { v.Origins = []string{"x"} })},
		{"an empty slice replaces", "client:\n  origins: []\n",
			nil, with(func(v *httpClient) { v.Origins = []string{} })},
		{"a map with a new key merges", "client:\n  headers:\n    trace: \"1\"\n",
			nil, with(func(v *httpClient) { v.Headers = map[string]string{"default": "1", "trace": "1"} })},
		{"a map key of the default is overwritten", "client:\n  headers:\n    default: \"2\"\n",
			nil, with(func(v *httpClient) { v.Headers = map[string]string{"default": "2"} })},
		{"an empty map adds nothing", "client:\n  headers: {}\n",
			nil, def},
		{"a nested struct merges field by field", "client:\n  inner:\n    a: 9\n",
			nil, with(func(v *httpClient) { v.Inner.A = 9 })},
		{"one map key from the environment merges", "client:\n  retries: 3\n",
			map[string]string{"DEFTEST_CLIENT__HEADERS__TRACE": "1"},
			with(func(v *httpClient) { v.Headers = map[string]string{"default": "1", "trace": "1"} })},
		{"a null field keeps the default", "client:\n  proxy: null\n",
			nil, def},
		{"a null section is the default", "client:\n",
			nil, def},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			c, _ := loadYAML(t, tt.doc, config.WithPrefix("DEFTEST_"))
			got, err := clientSection.Decode(c)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Decode = %+v (proxy %v), want %+v (proxy %v)", got, deref(got.Proxy), tt.want, deref(tt.want.Proxy))
			}
		})
	}
}

func deref(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// A default does not make a section optional: a missing section still fails,
// naming its key.
func TestSection_WithDefault_StillRequired(t *testing.T) {
	c, _ := loadYAML(t, "other: 1\n")
	_, err := clientSection.Decode(c)
	if err == nil {
		t.Fatal("Decode of a missing section with a default: expected an error, got nil")
	}
	assertContains(t, "Decode error", err.Error(), `section "client"`, "not found")
}

// Each decode calls the factory: a value one decode returned, and changed,
// is not what the next decode starts from.
func TestSection_WithDefault_FreshValuePerDecode(t *testing.T) {
	calls := 0
	s := config.NewSection[httpClient]("client").WithDefault(func() httpClient {
		calls++
		return defaultHTTPClient()
	})
	c, _ := loadYAML(t, "client:\n  retries: 1\n")
	first, err := s.Decode(c)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	first.Origins[0] = "changed"
	first.Headers["changed"] = "1"
	second, err := s.Decode(c)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if calls != 2 {
		t.Errorf("factory calls = %d, want 2", calls)
	}
	if !slices.Equal(second.Origins, []string{"a", "b"}) || !maps.Equal(second.Headers, map[string]string{"default": "1"}) {
		t.Errorf("second decode = %+v, want the factory's slice and map", second)
	}
}

// positiveRate validates itself, and fails as its zero value.
type positiveRate struct {
	RPS   int
	Burst int
}

func (r positiveRate) Validate() error {
	if r.RPS <= 0 {
		return errors.New("rps must be positive")
	}
	return nil
}

// Validate runs on the value merged over the default, and Default returns
// the factory's value unvalidated.
func TestSection_WithDefault_ValidatesTheMergedValue(t *testing.T) {
	plain := config.NewSection[positiveRate]("rate")
	defaulted := plain.WithDefault(func() positiveRate { return positiveRate{RPS: 10} })
	c, _ := loadYAML(t, "rate:\n  burst: 2\n")

	if _, err := plain.Decode(c); err == nil || !strings.Contains(err.Error(), "rps must be positive") {
		t.Errorf("Decode without a default = %v, want the validation error", err)
	}
	got, err := defaulted.Decode(c)
	if err != nil || got != (positiveRate{RPS: 10, Burst: 2}) {
		t.Errorf("Decode with a default = %+v, %v; want {10 2}", got, err)
	}

	invalid := plain.WithDefault(func() positiveRate { return positiveRate{Burst: 1} })
	if got := invalid.Default(); got != (positiveRate{Burst: 1}) {
		t.Errorf("Default = %+v, want the factory's value, unvalidated", got)
	}
}

func TestSection_Default(t *testing.T) {
	if got := clientSection.Default(); !reflect.DeepEqual(got, defaultHTTPClient()) {
		t.Errorf("Default = %+v, want the factory's value", got)
	}
	if got := config.NewSection[httpClient]("client").Default(); !reflect.DeepEqual(got, httpClient{}) {
		t.Errorf("Default without a factory = %+v, want the zero value", got)
	}
	// WithDefault returns a copy: the section it was called on keeps no default.
	plain := config.NewSection[positiveRate]("rate")
	_ = plain.WithDefault(func() positiveRate { return positiveRate{RPS: 1} })
	if got := plain.Default(); got != (positiveRate{}) {
		t.Errorf("Default of the section WithDefault was called on = %+v, want the zero value", got)
	}
}

func TestSection_WithDefault_Misuse(t *testing.T) {
	var zero config.Section[httpClient]
	for _, tt := range []struct {
		name  string
		call  func()
		parts []string
	}{
		{"a nil factory", func() { config.NewSection[httpClient]("client").WithDefault(nil) },
			[]string{"Section.WithDefault", `"client"`, "nil"}},
		{"a second default", func() { clientSection.WithDefault(defaultHTTPClient) },
			[]string{"Section.WithDefault", `"client"`, "already has a default"}},
		{"WithDefault on the zero Section", func() { zero.WithDefault(defaultHTTPClient) },
			[]string{"config: Section.WithDefault", "zero config.Section[config_test.httpClient]", "config.NewSection"}},
		{"Default on the zero Section", func() { zero.Default() },
			[]string{"config: Section.Default", "zero config.Section[config_test.httpClient]", "config.NewSection"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			msg := panicMessage(t, tt.call)
			for _, part := range tt.parts {
				if !strings.Contains(msg, part) {
					t.Errorf("panic %q does not contain %q", msg, part)
				}
			}
		})
	}
}

// A section with a default decodes as one without under both decoding modes:
// strictly, an unknown key is reported; weakly, it is ignored and a value is
// coerced.
func TestSection_WithDefault_DecodingModes(t *testing.T) {
	const doc = "client:\n  retries: true\n  retry: 1\n"

	strict, _ := loadYAML(t, doc)
	_, err := clientSection.Decode(strict)
	if err == nil {
		t.Fatal("strict Decode: expected an error, got nil")
	}
	assertContains(t, "strict Decode error", err.Error(), `unknown key "client.retry"`, `key "client.retries"`, "config.WithWeakDecoding()")

	weak, _ := loadYAML(t, doc, config.WithWeakDecoding())
	got, err := clientSection.Decode(weak)
	if err != nil {
		t.Fatalf("weak Decode: %v", err)
	}
	want := defaultHTTPClient()
	want.Retries = 1
	if !reflect.DeepEqual(got, want) {
		t.Errorf("weak Decode = %+v, want the default with retries 1", got)
	}
}

// A live section decodes over a fresh default at each reload, so a field
// removed from the file returns to its default.
func TestSection_WithDefault_Live(t *testing.T) {
	c, path := loadYAML(t, "client:\n  retries: 5\n  origins: [x]\n")
	live := mustLive(t, clientSection, c)
	if got := live.Load(); got.Retries != 5 || got.Timeout != 30*time.Second {
		t.Fatalf("initial = %+v, want retries 5 over the default", got)
	}

	writeFile(t, path, "client:\n  origins: [x]\n")
	res := mustReload(t, c)
	if got := live.Load(); got.Retries != 3 || !slices.Equal(got.Origins, []string{"x"}) {
		t.Errorf("after removing retries = %+v, want the default's 3 and origins [x]", got)
	}
	if !slices.Equal(res.Replaced, []string{"client"}) {
		t.Errorf("Replaced = %v, want [client]", res.Replaced)
	}
}

// A default factory that panics during a reload aborts it, naming the
// section, as a decode error does.
func TestSection_WithDefault_PanickingFactoryAbortsTheReload(t *testing.T) {
	explode := false
	s := config.NewSection[positiveRate]("rate").WithDefault(func() positiveRate {
		if explode {
			panic("factory exploded")
		}
		return positiveRate{RPS: 1}
	})
	c, path := loadYAML(t, "rate:\n  burst: 1\n")
	live := mustLive(t, s, c)

	explode = true
	writeFile(t, path, "rate:\n  burst: 2\n")
	_, err := c.Reload(t.Context())
	if err == nil {
		t.Fatal("Reload: expected an error, got nil")
	}
	assertContains(t, "Reload error", err.Error(), `live section "rate"`, "panic", "factory exploded")
	if got := live.Load().Burst; got != 1 {
		t.Errorf("Burst after the aborted reload = %d, want 1", got)
	}
}
