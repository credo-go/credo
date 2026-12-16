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
	key string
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

// Decode decodes the section from src into a T, a snapshot that a reload
// does not change. It decodes through src's Unmarshal, so a *Config decodes
// strictly unless it was loaded with [WithWeakDecoding], and a T that
// implements Validate() error is validated. A missing section, a decode
// failure and a failed validation are errors that name the section's key.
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

// decode decodes and validates the section from src, naming the key in a
// failure.
func (s Section[T]) decode(src RawConfig) (T, error) {
	var v T
	if err := src.Unmarshal(s.key, &v); err != nil {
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
