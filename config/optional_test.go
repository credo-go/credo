package config_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/credo-go/credo/config"
)

// cacheConfig validates itself through a pointer, and normalizes there.
type cacheConfig struct {
	TTL  int
	Mode string
}

func (c *cacheConfig) Validate() error {
	if c.TTL < 0 {
		return errors.New("ttl must not be negative")
	}
	if c.Mode == "" {
		c.Mode = "lru"
	}
	return nil
}

var (
	cacheOptional = config.NewSection[cacheConfig]("cache").Optional()
	cacheDefault  = config.NewSection[cacheConfig]("cache").
			WithDefault(func() cacheConfig { return cacheConfig{TTL: 60} }).
			Optional()
)

// A missing optional section decodes as its default, the zero T without a
// factory, validated through a pointer as Unmarshal validates; a present one
// decodes as any section does.
func TestSection_Optional_Decode(t *testing.T) {
	absent, _ := loadYAML(t, "app:\n  name: a\n")
	for _, tt := range []struct {
		name    string
		section config.Section[cacheConfig]
		want    cacheConfig
	}{
		{"without a default", cacheOptional, cacheConfig{Mode: "lru"}},
		{"with a default", cacheDefault, cacheConfig{TTL: 60, Mode: "lru"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.section.Decode(absent)
			if err != nil || got != tt.want {
				t.Errorf("Decode of the missing section = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}

	present, _ := loadYAML(t, "cache:\n  ttl: 5\n")
	if got, err := cacheDefault.Decode(present); err != nil || got != (cacheConfig{TTL: 5, Mode: "lru"}) {
		t.Errorf("Decode of the present section = %+v, %v; want {5 lru}", got, err)
	}

	invalid := config.NewSection[cacheConfig]("cache").
		WithDefault(func() cacheConfig { return cacheConfig{TTL: -1} }).
		Optional()
	_, err := invalid.Decode(absent)
	if err == nil {
		t.Fatal("Decode of a missing section with an invalid default: expected an error, got nil")
	}
	assertContains(t, "Decode error", err.Error(), `section "cache"`, "validation", "ttl must not be negative")
}

// A section that is not optional stays required, with or without a default.
func TestSection_NotOptional_StaysRequired(t *testing.T) {
	absent, _ := loadYAML(t, "app:\n  name: a\n")
	for _, s := range []config.Section[cacheConfig]{
		config.NewSection[cacheConfig]("cache"),
		config.NewSection[cacheConfig]("cache").WithDefault(func() cacheConfig { return cacheConfig{TTL: 1} }),
	} {
		if _, err := s.Decode(absent); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("Decode = %v, want a not-found error", err)
		}
	}
}

// Exists keeps its meaning: whether the sources hold the section, never
// whether it decodes.
func TestSection_Optional_Exists(t *testing.T) {
	absent, _ := loadYAML(t, "app:\n  name: a\n")
	if cacheDefault.Exists(absent) {
		t.Error("Exists of a missing optional section = true, want false")
	}
	present, _ := loadYAML(t, "cache:\n  ttl: 5\n")
	if !cacheDefault.Exists(present) {
		t.Error("Exists of a present optional section = false, want true")
	}
}

func TestSection_Optional_ZeroPanics(t *testing.T) {
	var zero config.Section[cacheConfig]
	msg := panicMessage(t, func() { zero.Optional() })
	for _, part := range []string{"config: Section.Optional", "zero config.Section[config_test.cacheConfig]", "config.NewSection"} {
		if !strings.Contains(msg, part) {
			t.Errorf("panic %q does not contain %q", msg, part)
		}
	}
}

// A live optional section comes and goes: absent at the start it holds its
// default, a reload that adds it applies it, and a reload that removes it
// returns it to the default instead of aborting.
func TestSection_Optional_LiveComesAndGoes(t *testing.T) {
	c, path := loadYAML(t, "app:\n  name: a\n")
	live := mustLive(t, cacheDefault, c)
	if got := live.Load(); got != (cacheConfig{TTL: 60, Mode: "lru"}) {
		t.Fatalf("initial = %+v, want the default", got)
	}

	writeFile(t, path, "app:\n  name: a\ncache:\n  ttl: 5\n")
	res := mustReload(t, c)
	if got := live.Load(); got != (cacheConfig{TTL: 5, Mode: "lru"}) {
		t.Errorf("after the section was added = %+v, want {5 lru}", got)
	}
	if !slices.Equal(res.Replaced, []string{"cache"}) || len(res.RestartRequired) != 0 {
		t.Errorf("result = %+v, want cache replaced and nothing to restart", res)
	}

	writeFile(t, path, "app:\n  name: a\n")
	res = mustReload(t, c)
	if got := live.Load(); got != (cacheConfig{TTL: 60, Mode: "lru"}) {
		t.Errorf("after the section was removed = %+v, want the default", got)
	}
	if !res.Published || !slices.Equal(res.Replaced, []string{"cache"}) {
		t.Errorf("result = %+v, want published with cache replaced", res)
	}
}

// A static optional section absent at the start and added by a reload is a
// change that takes a restart, as any static key is.
func TestSection_Optional_StaticAddedNeedsARestart(t *testing.T) {
	c, path := loadYAML(t, "app:\n  name: a\n")
	if _, err := cacheDefault.Decode(c); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	writeFile(t, path, "app:\n  name: a\ncache:\n  ttl: 5\n")
	res := mustReload(t, c)
	if !slices.Equal(res.RestartRequired, []string{"cache.ttl"}) {
		t.Errorf("RestartRequired = %v, want [cache.ttl]", res.RestartRequired)
	}
}

// A RawConfig of the application's own decodes an optional section through
// its Exists and Unmarshal.
func TestSection_Optional_CustomRawConfig(t *testing.T) {
	got, err := config.NewSection[int]("missing").WithDefault(func() int { return 3 }).Optional().Decode(customRaw{})
	if err != nil || got != 3 {
		t.Errorf("Decode = %d, %v; want the default 3", got, err)
	}
	got, err = config.NewSection[int]("port").WithDefault(func() int { return 3 }).Optional().Decode(customRaw{})
	if err != nil || got != 7 {
		t.Errorf("Decode = %d, %v; want the source's 7", got, err)
	}
}
