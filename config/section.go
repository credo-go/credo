package config

import (
	"fmt"
	"reflect"
)

// Section names a configuration section and the type it decodes into, once:
//
//	var AppSection = config.NewSection[AppConfig]("app")
//
// The key is a dotted path, as [Config.Unmarshal] takes. Declare a section
// with [NewSection], as a package-level variable. The zero Section, declared
// without NewSection, is not a section: every method that reads one panics
// with it, naming the method, its type and NewSection.
//
// The descriptor is the receiver of the call that reads it. Its [Section.Decode]
// method value is an ordinary constructor over the configuration, so binding a
// section in the container needs no App method:
//
//	app.Provide(AppSection.Decode) // a snapshot of the section, bound in DI
//
// A section may declare a default: [Section.WithDefault] takes a factory that
// each decode starts from, so a key no source sets keeps the factory's value.
// The default lives on the section, not on the type, so two sections of one
// type take different defaults, and any func() T is a factory:
//
//	var BillingClient = config.NewSection[HTTPClientConfig]("clients.billing").
//	    WithDefault(DefaultHTTPClientConfig)
//
// A section is required unless it is declared optional: [Section.Optional]
// makes a missing section decode as its default.
//
// The methods that declare return a copy; a declared Section is never
// changed.
//
// A section is a snapshot unless it is declared live: [Section.Live] binds a
// handle whose value each reload that changes the section replaces. A section
// is static or live within one configuration, and every read through its
// descriptor records which, so reading one section both ways fails.
//
// A section that only one constructor reads, such as the section a database
// is opened from, is decoded in that constructor and not bound; two sections
// that decode into one type are each decoded where they are used, or bound
// under types of their own.
type Section[T any] struct {
	key      string
	def      func() T // the default factory; nil without one
	optional bool     // a missing section decodes as its default
}

// NewSection returns the descriptor of the section at key, a dotted path, that
// decodes into a T. It panics for an empty key, which names no section: a
// section is declared once, at registration, and an empty key there is a
// mistake in the program.
func NewSection[T any](key string) Section[T] {
	if key == "" {
		panic(fmt.Sprintf(
			`config: NewSection[%s]: empty section key; name the section with its dotted key, as config.NewSection[T]("app") does`,
			reflect.TypeFor[T]().String()))
	}
	return Section[T]{key: key}
}

// Key returns the section's dotted key, as given to [NewSection]. For the zero
// Section it returns the empty string.
func (s Section[T]) Key() string {
	return s.key
}

// WithDefault returns a copy of the section that decodes over fn's value:
// each read of the section — [Section.Decode], [Section.Live] and each reload
// of a live section, credo.App.GetConfig and MustGetConfig — calls fn and
// decodes the section's keys into the value it returns, with the decoder a
// file over a lower file is read with. So, over the default:
//
//   - a field no source sets keeps the default, and an explicit zero is a
//     value;
//   - a slice a source sets replaces the default's;
//   - a map merges key by key, the source's key winning: one key set by a
//     file or an environment variable adds to the default map, and an empty
//     map adds nothing;
//   - a nested struct merges field by field;
//   - a null, for a field or for the whole section, names no value, so the
//     default stays.
//
// Configuration therefore cannot remove a key of a default map or clear a
// default pointer: a setting an operator must be able to turn off is a field
// with an explicit value, such as an Enabled bool. The entries of a section
// of type map[string]V take no default each; a nested struct takes another
// section's default explicitly, Client: BillingClient.Default().
//
// fn is called once per decode, so each decode and each reload starts from a
// fresh value; a factory that returns a package-level slice or map shares it
// with every value decoded from it. Validate, when T has it, runs on the
// merged value. A default does not make a section optional: a missing section
// still fails, naming its key.
//
// WithDefault panics for a nil fn and for a section that already has a
// default.
func (s Section[T]) WithDefault(fn func() T) Section[T] {
	s.mustDeclared("WithDefault")
	if fn == nil {
		panic(fmt.Sprintf("config: Section.WithDefault: nil factory for section %q", s.key))
	}
	if s.def != nil {
		panic(fmt.Sprintf("config: Section.WithDefault: section %q already has a default; declare one default per section", s.key))
	}
	s.def = fn
	return s
}

// Optional returns a copy of the section that a source may leave out: a
// missing optional section decodes as [Section.Default], the zero T without
// a factory, and runs Validate through a pointer, as [Config.Unmarshal] does.
// A section that is not optional is required with or without a default:
// missing, it fails naming its key, the check that catches a misspelled
// section name in a file. [Section.Exists] keeps its meaning: whether the
// sources hold the section.
//
// A live optional section comes and goes: absent at the start it holds its
// default, a reload that adds it applies it, and a reload that removes it
// returns it to its default.
func (s Section[T]) Optional() Section[T] {
	s.mustDeclared("Optional")
	s.optional = true
	return s
}

// Default returns the section's default: the value of the factory given to
// [Section.WithDefault], or the zero T without one. It is not validated. It
// serves a test that changes a few fields under [Fixed], and a nested struct
// that takes another section's default explicitly.
func (s Section[T]) Default() T {
	s.mustDeclared("Default")
	return s.initial()
}

// Decode decodes the section from src into a T, a snapshot that a reload
// does not change. It decodes through src's Unmarshal over the section's
// default ([Section.WithDefault]), so a *Config decodes strictly unless it
// was loaded with [WithWeakDecoding], and a T that implements Validate()
// error is validated. A missing section, a decode failure and a failed
// validation are errors that name the section's key.
//
// Over a *Config, Decode records a static read of the section, and fails
// when the configuration reads the section, a section nested in it or one
// containing it as live, naming both reads.
func (s Section[T]) Decode(src RawConfig) (T, error) {
	s.mustDeclared("Decode")
	if c, ok := src.(*Config); ok && c.initialized() {
		if err := c.recordStatic(s.key, s.describe("Decode")); err != nil {
			var zero T
			return zero, err
		}
	}
	return s.decode(src)
}

// Exists reports whether the section is present in src, through src's
// Exists. It answers the question an optional section raises before anything
// is decoded: whether to register what the section configures.
//
//	if CacheSection.Exists(cfg) {
//	    // register the cache module
//	}
//
// Exists decodes nothing, so a section that is present and invalid still
// reports true and fails where it is decoded, and it records no read: a
// section may be probed and then read as static or as live.
func (s Section[T]) Exists(src RawConfig) bool {
	s.mustDeclared("Exists")
	return src.Exists(s.key)
}

// initial returns the value a decode starts from: the default factory's, or the
// zero T.
func (s Section[T]) initial() T {
	if s.def == nil {
		var zero T
		return zero
	}
	return s.def()
}

// decode decodes and validates the section from src over its default,
// naming the key in a failure. A missing optional section is its default,
// validated as Unmarshal validates.
func (s Section[T]) decode(src RawConfig) (T, error) {
	v := s.initial()
	var err error
	if s.optional && !src.Exists(s.key) {
		if vd, ok := any(&v).(interface{ Validate() error }); ok {
			if verr := vd.Validate(); verr != nil {
				err = fmt.Errorf("config: validation: %w", verr)
			}
		}
	} else {
		err = src.Unmarshal(s.key, &v)
	}
	if err != nil {
		var zero T
		return zero, fmt.Errorf("config: section %q: %w", s.key, err)
	}
	return v, nil
}

// mustDeclared panics, naming method, for the zero Section.
func (s Section[T]) mustDeclared(method string) {
	if s.key == "" {
		zeroSectionPanic[T](method)
	}
}

// zeroSectionPanic is kept out of mustDeclared so that the methods stay small.
//
//go:noinline
func zeroSectionPanic[T any](method string) {
	panic(fmt.Sprintf("config: Section.%s: the section is a zero config.Section[%s]; declare it with config.NewSection",
		method, reflect.TypeFor[T]().String()))
}

// describe names the read for diagnostics: config.NewSection[T]("key").method.
func (s Section[T]) describe(method string) string {
	return fmt.Sprintf("config.NewSection[%s](%q).%s", reflect.TypeFor[T]().String(), s.key, method)
}
