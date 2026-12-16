package config_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/credo-go/credo/config"
)

// mustGet reads one key of c through a Section, failing the test on error.
func mustGet[T any](t *testing.T, c config.RawConfig, key string) T {
	t.Helper()
	v, err := config.NewSection[T](key).Decode(c)
	if err != nil {
		t.Fatalf("NewSection[%T](%q).Decode: %v", v, key, err)
	}
	return v
}

type sectionDB struct {
	Host string
	Port int
}

// sectionApp validates itself, so Decode's validation path is exercised.
type sectionApp struct {
	Name string
}

func (a sectionApp) Validate() error {
	if a.Name == "" {
		return errors.New("name is required")
	}
	return nil
}

func loadSectionDoc(t *testing.T, doc string) *config.Config {
	t.Helper()
	c, err := config.LoadBytes([]byte(doc), config.FormatJSON, config.WithoutProcessEnv(), config.WithoutDotenv())
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	return c
}

func TestSectionDecode(t *testing.T) {
	c := loadSectionDoc(t, `{"database":{"host":"db","port":5432},"server":{"port":8080},"app":{"name":""}}`)

	t.Run("struct section", func(t *testing.T) {
		got, err := config.NewSection[sectionDB]("database").Decode(c)
		if err != nil || got != (sectionDB{Host: "db", Port: 5432}) {
			t.Errorf("Decode = %+v, %v; want {db 5432}", got, err)
		}
	})

	t.Run("primitive leaf", func(t *testing.T) {
		if got := mustGet[int](t, c, "server.port"); got != 8080 {
			t.Errorf("server.port = %d, want 8080", got)
		}
	})

	t.Run("missing section names the key", func(t *testing.T) {
		got, err := config.NewSection[sectionDB]("does.not.exist").Decode(c)
		if err == nil || !strings.Contains(err.Error(), `"does.not.exist"`) || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("Decode = %v, want a not-found error naming the key", err)
		}
		if got != (sectionDB{}) {
			t.Errorf("error path returned %+v, want the zero value", got)
		}
	})

	t.Run("failed validation names the key", func(t *testing.T) {
		_, err := config.NewSection[sectionApp]("app").Decode(c)
		if err == nil || !strings.Contains(err.Error(), `section "app"`) || !strings.Contains(err.Error(), "name is required") {
			t.Fatalf("Decode = %v, want the validation error naming section \"app\"", err)
		}
	})
}

func TestNewSection(t *testing.T) {
	t.Run("Key returns the key", func(t *testing.T) {
		if got := config.NewSection[sectionDB]("databases.default").Key(); got != "databases.default" {
			t.Errorf("Key = %q, want databases.default", got)
		}
	})

	t.Run("an empty key panics", func(t *testing.T) {
		msg := panicMessage(t, func() { config.NewSection[sectionDB]("") })
		for _, part := range []string{"NewSection[config_test.sectionDB]", "empty section key", `config.NewSection[T]("app")`} {
			if !strings.Contains(msg, part) {
				t.Errorf("panic %q does not contain %q", msg, part)
			}
		}
	})
}

// TestSection_Zero: a Section declared without NewSection is not a section.
// Every method that reads one panics, naming the method, the type and
// NewSection; Key answers the empty string.
func TestSection_Zero(t *testing.T) {
	var zero config.Section[sectionDB]
	c := loadSectionDoc(t, `{"database":{"host":"db","port":5432}}`)

	if got := zero.Key(); got != "" {
		t.Errorf("Key = %q, want the empty string", got)
	}
	for _, tt := range []struct {
		method string
		call   func()
	}{
		{"Decode", func() { _, _ = zero.Decode(c) }},
		{"Live", func() { _, _ = zero.Live(c) }},
		{"Exists", func() { _ = zero.Exists(c) }},
	} {
		t.Run(tt.method, func(t *testing.T) {
			msg := panicMessage(t, tt.call)
			for _, part := range []string{"config: Section." + tt.method, "zero config.Section[config_test.sectionDB]", "config.NewSection"} {
				if !strings.Contains(msg, part) {
					t.Errorf("panic %q does not contain %q", msg, part)
				}
			}
		})
	}
}

// panicMessage runs call and returns the text of its panic, failing the test
// when it does not panic.
func panicMessage(t *testing.T, call func()) (msg string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected a panic, got none")
		}
		msg = fmt.Sprint(r)
	}()
	call()
	return ""
}

// customRaw is a RawConfig of the application's own, which Decode reads
// through its Unmarshal like any other.
type customRaw struct{}

func (customRaw) Unmarshal(key string, dst any) error {
	if key != "port" {
		return errors.New("absent")
	}
	*(dst.(*int)) = 7
	return nil
}

func (customRaw) Exists(key string) bool { return key == "port" }

func TestSectionDecodeCustomRawConfig(t *testing.T) {
	if got := mustGet[int](t, customRaw{}, "port"); got != 7 {
		t.Errorf("port = %d, want 7", got)
	}
}

func TestSectionExists(t *testing.T) {
	c := loadSectionDoc(t, `{"database":{"host":"db","port":5432},"app":{"name":""},"flag":false}`)

	tests := []struct {
		name string
		got  bool
		want bool
	}{
		{"a present section", config.NewSection[sectionDB]("database").Exists(c), true},
		{"a present leaf", config.NewSection[int]("database.port").Exists(c), true},
		{"a present leaf holding a zero value", config.NewSection[bool]("flag").Exists(c), true},
		{"a missing section", config.NewSection[sectionDB]("cache").Exists(c), false},
		{"a missing leaf of a present section", config.NewSection[string]("database.user").Exists(c), false},
		// Exists decodes nothing: the section fails validation where it is
		// decoded, and is present all the same.
		{"a present section that fails validation", config.NewSection[sectionApp]("app").Exists(c), true},
		{"a present section named with another type", config.NewSection[int]("database").Exists(c), true},
		{"a custom RawConfig, present", config.NewSection[int]("port").Exists(customRaw{}), true},
		{"a custom RawConfig, missing", config.NewSection[int]("host").Exists(customRaw{}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("Exists = %v, want %v", tt.got, tt.want)
			}
		})
	}
}

// Exists records no read, so a section that was probed is read as static or
// as live afterwards, and a section that was read either way is still probed.
func TestSectionExists_RecordsNoRead(t *testing.T) {
	const doc = `{"database":{"host":"db","port":5432}}`
	section := config.NewSection[sectionDB]("database")

	t.Run("probed, then read as live", func(t *testing.T) {
		c := loadSectionDoc(t, doc)
		if !section.Exists(c) {
			t.Fatal("Exists = false, want true")
		}
		if _, err := section.Live(c); err != nil {
			t.Fatalf("Live after Exists: %v", err)
		}
		if !section.Exists(c) {
			t.Error("Exists after Live = false, want true")
		}
	})

	t.Run("probed, then read as static", func(t *testing.T) {
		c := loadSectionDoc(t, doc)
		if !section.Exists(c) {
			t.Fatal("Exists = false, want true")
		}
		if _, err := section.Decode(c); err != nil {
			t.Fatalf("Decode after Exists: %v", err)
		}
		if !section.Exists(c) {
			t.Error("Exists after Decode = false, want true")
		}
	})
}
