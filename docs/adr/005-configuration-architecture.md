# ADR-005: Configuration Architecture

**Status:** Accepted **Date:** 2026-03-01 **Depends on:** ADR-004 **Related:** ADR-014, ADR-020 **Specification:** [Config spec](../specs/config.md) **Guide:** [Configuration guide](../guides/configuration.md)

## Context

Credo's config system must address two fundamental needs:

1. **Framework bootstrap**: The framework's own needs such as server port, timeout, and observability settings.
2. **Application config**: Application-specific settings such as database connection, API keys, and business logic parameters.

A naive approach (string key-based API like `GetString("db.host")`, `GetInt("server.port")`) creates the following problems:

- **Type-unsafe**: `Get("key") any` → caller is forced to type-assert
- **Error-swallowing**: `GetString("key")` returns zero value if not found, error silently lost — conflicts with the "errors are values" principle
- **Two parallel APIs**: Offering struct decoding beside untyped key getters (`Get(key) any`, `GetString`) increases cognitive load, developers get directed to the wrong path
- **Runtime key lookup**: Config is loaded at startup. There is almost no need for dynamic key lookup at runtime (plugin/extension system and feature flags are not in current scope)

Loading itself has failure modes of its own: ambient sources (a stray `.env` in the working directory, a `CREDO_*` variable in the process environment) silently change configuration and leak into tests, a misspelled key silently becomes a default value, and coercing a value across kinds masks a type error in a file whose values are already typed. Process environment and `.env` values are strings, though, so a decoder that refused every string for a typed field would refuse every override of one.

Reading a section has failure modes too. When every read names the section's key and type itself — a constructor, the composition root, a test — a misspelled key or a mismatched type at one read surfaces only when that read runs, and two spellings of one read on two holders drift apart. A test configuration that accepts every key passes where the same wiring fails in production on a missing section.

## Decision

### Config = Typed Snapshot via DI

Config is positioned as a "snapshot produced at startup," not as a "globally accessed service." `config.Load()` produces a `RawConfig`; each section is named once, by a typed descriptor that decodes it at the boundary, and the typed value is bound in DI ([below](#a-section-is-named-once-configsectiont)). Business code receives typed config via constructors — string keys never appear beyond the module boundary.

A section is a snapshot unless it is declared live. A section bound through its descriptor's `Decode` is decoded once, and a change to it takes a restart; a section bound through `Live` is a `*config.Live[T]` whose value a reload replaces whole once every live section the reload changes has validated. A section is static or live within one configuration, never both, and every key no live section covers is reported as needing a restart ([ADR-020](020-reload-and-partial-config-reload.md#a-section-is-a-snapshot-unless-it-is-declared-live)).

Use of string keys in business code is documented as an **anti-pattern**.

### RawConfig: 2-Method Interface

`RawConfig` is limited to `Unmarshal(key, &dst) error` + `Exists(key) bool`: no scalar getters, no `Get(key) any`. `Unmarshal` decodes primitives as well as structs, following the `encoding/json.Unmarshal` precedent, so a single value needs no wrapper struct. Two methods keep custom implementations (a `WithRawConfig` store) trivial; the typed reader is the section descriptor (below), which reads any `RawConfig`.

### config.Load() Returns Error, Not Panic

`config.Load()` performs I/O and returns `(*config.Config, error)` — the concrete type, which satisfies `RawConfig`. Each call produces an independent `Config`; there is no package-global instance. Load returns I/O, parse and option errors, and a section's `Validate()` error returns from `Unmarshal` and so from the section's `Decode`; neither panics, because config errors are expected operational outcomes and returning them is Go-idiomatic and assertable in tests.

### credo.New() Auto-Loads and Registers RawConfig

`credo.New()` loads configuration through `config.Load()` when no `RawConfig` is given, so the zero-config path works out of the box; `credo.WithRawConfig(rc)` supplies a pre-loaded store and bypasses the auto-load. The `RawConfig` is always registered in the DI container. File selection belongs to the `config.Load` options (`config.WithFiles`, …): the root package deliberately does not duplicate them, so a missing `RawConfig` always means "use Credo's default discovery".

**The automatic load says what it read.** An application that passes only options still takes `config.json`, `.yaml` or `.yml`, a `.env` and the `CREDO_*` environment as input, whether or not its author knows of them, and a file left in the working directory changes `server.*`. `New` therefore writes one record at construction that names the files found, the `.env` file read and the environment prefix, and never a key or a value. The loader keeps that list and `*config.Config` exposes it as `Sources()`, so an application that loads explicitly logs the same record; `New` with `WithRawConfig` loads nothing and writes none. The record is written at Info when a file or a `.env` was read and at Debug when the load found only the environment: a file on disk is the input an author may not know of, while the environment is read by every start and would put a line of no news into every log. Rejected: Info always, for that reason, and Debug always, which hides the record in the default logger, where the case it exists for goes unseen.

### The Default Logger Is Configured: the `log` Section

Without `credo.WithLogger`, `New` builds the App's logger from the top-level `log` section: `log.level` (`debug`, `info`, `warn`, `error`; `info` when unset) and `log.format` (`text`, `json`; `text` when unset), written to stderr. A service that wants JSON records in production and a level it can raise during an incident is the ordinary case, and before the section it had to load the configuration ahead of `New`, declare a section of its own and wire a `slog.LevelVar` to it by hand. Without the section the logger is built from its defaults, a text handler on stderr at Info, as the framework default logger writes, so a configuration that says nothing about logging behaves as before.

`WithLogger` stays the whole-source override, as `WithTLSConfig` is for TLS: when it is set the section is not read, neither decoded nor validated, so an application that builds its own logger may keep a section named `log` for it. The section is the framework's and is decoded like `server`, strictly under the default policy: an application section of that name with other keys fails `New`, and the error says whose section it is and the two ways out, renaming the application's section or passing the logger. The values are matched without regard to case, so `CREDO_LOG__LEVEL=DEBUG` reads as the file's `debug` does.

The section is live. A `*config.Config` holds it as a live section ([ADR-020](020-reload-and-partial-config-reload.md#a-section-is-a-snapshot-unless-it-is-declared-live)), and a reload applies both keys to the logger and to every logger derived from it: the level through one `slog.LevelVar`, the format by swapping the handler behind one atomic load, with the attributes and groups of a derived logger replayed on the new handler. A reload with an unknown level or format is aborted like any live section that fails validation, and the logger keeps what it had. A `RawConfig` of another type cannot reload, and the section is decoded once.

The App's logger always writes through one forwarding handler, whatever its source — the section's handler or the handler of the logger given with `WithLogger` — so the handler can be wrapped after `New`. `App.UseLogHandler(wrap)`, one registration made by the observability module, wraps it for every logger already derived from the App's, and a reload of the section re-applies the wrap to the handler the new format selects, so the level and the format still follow the section ([ADR-014](014-observability.md#the-infra-shape-and-the-seams-v1-freezes)). Rejected: a wrap option on `New`, which would make installing the module two calls, and wrapping only the `WithLogger` logger, which leaves the live section unwrappable.

The section is declared with the API applications use: `config.NewSection[logConfig]("log").WithDefault(…).Optional()`, its factory returning level `info` and format `text` ([below](#a-section-declares-its-optionality-optional)). It takes a factory so that an absent section, one emptied to `log:` and one that spells the defaults out decode to one value, and a reload between them does not replace the logger ([ADR-020](020-reload-and-partial-config-reload.md#all-or-nothing-for-validation-one-generation-for-reads)). Optional, it is held live whether or not the sources have it, so it comes and goes: a reload that adds it reconfigures the logger, and a reload that removes it returns the logger to the defaults. The keys are matched without regard to case, so `INFO` after `info` is a different value that builds the same handler, which is accepted. Rejected: reading the section only when present, under which a section added by a reload took a restart and one removed from the sources aborted the reload, so a deployment had to write the section from the start to change the level at runtime.

Rejected:

- **`server.log`:** it collides with no application section, but `server` is static and a section has one nature, so the level could not follow a reload.
- **A level alone, with the format left to `WithLogger`:** the format is the other half of the same need, and an application that only wants JSON records would still build a logger and lose the configured level.
- **An output key (`log.output`, a file path):** where a process writes its log belongs to the supervisor or the container runtime, and a file brings rotation with it. An application that needs another writer passes its logger.
- **Reading the section beside `WithLogger`, to set the level of the given logger:** the framework cannot set the level of a handler it did not build.

### A Section Is Named Once: `config.Section[T]`

A section's key and its type are named once, by a typed descriptor that every reader of the section takes:

```go
var AppSection = config.NewSection[AppConfig]("app")

app.Provide(AppSection.Decode)       // a snapshot of the section, bound in DI
cfg := app.MustGetConfig(AppSection) // the same descriptor in the composition root
```

`config.Section[T]` is a struct with unexported fields, built by `config.NewSection[T any](key string) Section[T]`; `Key()` returns its key. A struct carries what a section declares beside its key, and its methods return copies, so a declaration reads as one expression and a descriptor is never changed once declared. `Section[T].Decode(src config.RawConfig) (T, error)` decodes the section through `Unmarshal`, which runs the target's `Validate`. `NewSection[T]("")` panics at the declaration, a registration misuse under the root's panic-vs-error rule. The zero `Section`, declared without `NewSection`, is therefore only ever a section that was never declared: `Decode`, `Live` and `Exists` panic with it, naming the method, the type and `config.NewSection`, as every method that takes a zero `credo.Key[T]` does, and `Key()` returns the empty string, as `Key[T].String` answers for a zero key. Bound with `Provide(s.Decode)`, that panic is the binding's `*credo.PanicError`, returned by `Resolve` or by the start. It lives in `config` and needs no root import, since `credo.RawConfig` is an alias of `config.RawConfig`. The descriptor is the receiver of the call that reads it, where a request key is an argument of its carrier, `c.Get(key)`: the descriptor's method value is the constructor `Provide` takes, while a request value has the Context as its one carrier.

`Decode`'s method value is an ordinary constructor over the framework's `RawConfig` binding, so binding a section needs no App method: a missing section or a failed validation is a constructor error at `Resolve` or at start that names the key, not a registration panic, and a second binding of one type panics with the container's message and its remedy. The bound value is the section's `T`, a snapshot. ADR-001's automatic loading and the rejection of `IOptions<T>` (below) stand: the descriptor binds the section's `T` unwrapped, and only a section declared live is wrapped ([ADR-020](020-reload-and-partial-config-reload.md#a-section-is-a-snapshot-unless-it-is-declared-live)).

A section that only one constructor reads is decoded in that constructor and not bound: two databases whose sections both decode into `sqldb.Config` each call their own section's `Decode` where they are opened, and the databases are what the container binds. A section that business code receives is bound once, or under a type of its own.

**One reader per holder.** `section.Decode(cfg)` reads a section from a `*config.Config`, so the configuration has no getter of its own. `App.GetConfig` and `App.MustGetConfig` stay for the composition root, which holds the App rather than its configuration, and take the descriptor: `app.GetConfig(AppSection)` infers `T`, and a section named at the call is `app.GetConfig(config.NewSection[AppConfig]("app"))`. They are composition-root sugar, not a runtime service locator: `*credo.Context` has no `App()` accessor, so handlers and services cannot reach them through the request, and typed values still flow to business code via DI. `MustGetConfig` panics, matching `MustResolve` and the registration calls for fail-fast startup wiring. `App.ConfigExists` is the third and takes the descriptor too: "is the optional section present?" is to configuration what `Has[T]` is to bindings, a question registration code asks before `Resolve` is available, and it is answered by `section.Exists(cfg)`, the descriptor's probe. `testutil`'s empty configuration honours the missing-key contract: its `Unmarshal` returns the not-found error a real `*config.Config` returns, and `Exists` stays false.

Rejected: an App method that binds a section, which `Provide` with `Decode` already does; `App.ConfigExists(key string)`, the one configuration method on `App` that would take a string key where the other two take the descriptor, so that an optional section is probed under one spelling and read under another; a named string type, `type Section[T any] string`, under which an untyped key converted to a descriptor, which cannot carry a default or an optionality beside the key; `NewSection` accepting an empty key and `Decode` failing on it later, which defers a mistake in the declaration to the first read; an error from `Decode` and `Live` and `false` from `Exists` for a zero `Section`, which, once `NewSection("")` panics, can only be a section that was never declared, and which `Exists` would report as a section the sources lack; reporting unknown top-level keys by recording the sections a run decodes, which would flag a section first decoded after the start, one only another deployment reads and, under `WithPrefix("")`, every process variable; and configuration carried in the context or a framework carrier, which could hold only the untyped `RawConfig` and would put string keys into business code, the service locator ADR-004 rejects.

### A Section Declares Its Default: `WithDefault`

A section's default is a factory on its descriptor, and every read of the section decodes over the factory's value with the decoder as it is:

```go
var BillingClient = config.NewSection[HTTPClientConfig]("clients.billing").
    WithDefault(func() HTTPClientConfig {
        return HTTPClientConfig{Timeout: 30 * time.Second}
    })
```

`Section[T].WithDefault(fn func() T) Section[T]` returns a copy whose `Decode`, `Live` (at the start and at each reload), `App.GetConfig` and `App.MustGetConfig` read the section as `v := fn()` followed by the `Unmarshal` of its key into `&v`; `Validate` runs on the merged value. `fn` is called once per decode, so each decode and each reload starts from a fresh value. `Section[T].Default() T` returns `fn()`, or the zero `T` without a factory, unvalidated: a test overrides a few fields of it under `config.Fixed`, and a nested struct composes another section's default explicitly, `Client: BillingClient.Default()`. A nil `fn`, or a second `WithDefault` on one section, panics as a registration misuse. A default does not make a section optional: a missing section still fails, naming its key, so a misspelled section name in a file fails where the section is read. Raw `Config.Unmarshal` is unchanged and applies no default: a pre-filled target keeps the meaning its caller gives it.

The default lives on the section, not on the type: two sections of one type take different defaults, a type from another package takes one without a wrapper, the factory's signature is checked by the compiler, and a default the type owns is still one line, `WithDefault(DefaultHTTPClientConfig)`. With today's decoder a default reads as a lower file does for every value a source can state: an absent field keeps it, an explicit zero is a value, a slice replaces, a map merges key by key (so one map key from the environment adds to a default map), an empty map adds nothing, a nested struct merges field by field. A null, for a field or for the whole section, names no value, so the default stays, and a reload decodes over a fresh default, so a field removed from the file returns to its default and a value is a function of the current sources, never of the reload history. Two boundaries follow and the spec records them: configuration cannot remove an entry of a default map or clear a default pointer (a setting an operator must turn off is a field with an explicit value, such as an `Enabled` bool), and the entries of a dynamic `map[string]T` section take no per-entry default (fixed entries are separate descriptors; dynamic ones take their defaults in `Validate` or in the constructor that reads them).

A reload that panics in a live section's decode — its factory or its `Validate` — is aborted, naming the section, as a decode error aborts it; nothing is published.

Rejected:

- **The default as a method on `T`** (`func (T) Default() T`, found through an interface): one default per type; no method on another package's type without a wrapper; an implicit interface that a misspelled method or a mismatched receiver silently misses, and that `Unmarshal`, which takes `any`, cannot match without knowing `T`.
- **A string section type with a package-level registry of defaults keyed by section**: global state, and a second place that names the section.
- **Functional options** (`NewSection[T](key, WithDefault(fn), Optional())`): Go cannot infer `T` for `Optional()`, and non-generic options push a factory's type mismatch to run time. The descriptor's methods return copies instead, so a declaration reads as one expression.
- **Turning on mapstructure's `ZeroFields`**: it replaces a default map where a file merges it, so `CREDO_CLIENT__HEADERS__X_TRACE=1` drops every default header without a word; `{}` clears a Go default and does nothing over a file; a null field and a null section take opposite meanings unless the section is guarded; and `Unmarshal` changes for every caller that pre-fills, a break that compiles.
- **The default encoded into the source tree as its lowest layer**: a struct-to-map round trip through reflection, which loses unexported state and types decoded through `TextUnmarshaler`.
- **`WithDefaultValue(T)` beside `WithDefault(func() T)`**: two ways to do one thing, and a plain value shares its slices and maps across decodes and reloads unless it is deep-copied through reflection.
- **A `default:` struct tag**: it brings back the tags `MapFieldName` removed, a value in it is checked only at run time, and a tag beside a factory is two ways to state one default.

### A Section Declares Its Optionality: `Optional`

A section is required unless it is declared optional. `Section[T].Optional() Section[T]` returns a copy that a source may leave out: a missing optional section decodes as `Default()` — the zero `T` without a factory — and runs `Validate` through a pointer, as `Unmarshal` does. A section that is not optional stays required with or without a default: missing, it fails naming its key, as before. `Exists` and `App.ConfigExists` keep their meaning, whether the sources hold the section. A live optional section comes and goes ([ADR-020](020-reload-and-partial-config-reload.md#a-section-is-a-snapshot-unless-it-is-declared-live)).

```go
var NotifyClient = config.NewSection[HTTPClientConfig]("clients.notify").
    WithDefault(DefaultHTTPClientConfig).
    Optional()
```

Optionality is declared, not implied by a default. Rejected: "a section with a default is optional", because a missing required section is the only check that catches a misspelled section name (`clinet:`), and the default would run silently in its place. An `Exists` branch in application code stays possible and is no longer needed to treat an absent section as its default. A misspelled optional section is not caught: optionality gives up the missing-section check for that section.

**The framework's sections use the same API.** `log` is optional with a default ([above](#the-default-logger-is-configured-the-log-section)), and `server` is `config.NewSection[serverConfig]("server").Optional()`, read through its descriptor present or absent, so the configuration records it as static either way. `server` takes no factory: `ReadHeaderTimeout`, `MaxBodyBytes`, `ShutdownTimeout` and `ReloadTimeout` document zero as the default (`max_body_bytes: 0` and `WithMaxBodyBytes(0)` are 4 MiB, and a negative value lifts the limit), applied after the section and the `With*` options, and a factory would make an explicit 0 a value: a zero-byte body limit answers every request body with 413. Rejected: a private path for framework sections, which would leave two patterns to document; moving `server`'s defaults into a factory, which changes the meaning of a documented 0.

### RawConfig Defined in config/ Package

The `RawConfig` interface is defined in the `config/` package to avoid circular imports (config/ needs to return it, root needs to accept it). The root package re-exports it as `credo.RawConfig` via a type alias.

### Cascade Merge of Config Files

Config file loading uses cascade merge: all found base files are merged (later files override earlier for overlapping keys), and when `CREDO_ENV` is set the env-specific files merge on top. An environment overrides only the keys it changes, without code changes and without repeating the base keys. File names and order: [config spec](../specs/config.md#source-precedence--discovery).

### Dotenv Path Resolution

The `.env` path can be named in code (`WithDotenvPath`), through the `CREDO_ENV_FILE` variable, or left at the default `.env` in the working directory. A binary-relative deployment cannot rely on the working directory, and a variable an operator must know about is hidden knowledge, so the path is also settable in code. A path someone named explicitly is required — naming it states intent, so a missing file fails the load — while `WithDotenvOptional()` downgrades that to a warning so callers need not pre-check the file, and the default `.env` stays optional for zero-config local development. Resolution order and the bootstrap keys: [config spec](../specs/config.md#env-resolution-policy).

### `.env` Entries Are Not Prefix-Filtered

Process environment variables are prefix-filtered (default `CREDO_`); `.env` entries are not. A `.env` file is project-scoped — it lives with the project and is not shared with other processes — so a namespace prefix only adds verbosity, while the process environment shares one global namespace with the OS and other tools, where prefix filtering is essential. This matches the convention of most frameworks (Laravel, Django, Express, GoFr).

### Source Opt-Outs (Hermetic Loading)

`WithoutProcessEnv()` and `WithoutDotenv()` each remove a configuration source entirely. A deployment that mandates one authoritative config file (reproducible images, security-sensitive services) and a test suite that must not inherit the developer's shell both need to shut out ambient sources. The opt-out kills the whole source, bootstrap keys (`CREDO_ENV`, `CREDO_ENV_FILE`) included, rather than only its merge layer, so "the process environment does not exist for config purposes" holds without exceptions; reload replays the opt-outs, so a disabled source cannot leak in later. Combined with explicit files (or an embedded document), loading is fully hermetic. Mechanics: [config spec](../specs/config.md#source-opt-outs--hermetic-loading).

### Strict Decoding by Default

`config.Load` decodes strictly unless told otherwise: an unknown key is an error naming its key path, and a value is not coerced across kinds. The policy rides on the `Config` instance, so it covers `Unmarshal`, a section's `Decode`, the decoding of a reload's candidate and the framework's own `server` section in `credo.New`.

Strings parse into basic types. Process environment and `.env` values are strings, so a strict mode that refused every string for a typed field would refuse every override of one. The default therefore adds mapstructure's `StringToBasicTypeHookFunc` beside the duration and `TextUnmarshaler` hooks that stay on in both modes: `CREDO_SERVER__PORT=9090` decodes into an `int`. Conversions across kinds stay refused — a boolean into a number, a number into a string, a scalar into a slice. The hook does not know a value's source, so a quoted number in a file decodes too; parsing a string by its target type is not a conversion between kinds.

`config.WithWeakDecoding()` is the opt-in, and its contract is one sentence: mapstructure's weak coercion. A refused value's error names the key path, the conversion refused and `config.WithWeakDecoding()` as the remedy. The error guarantee is scoped rather than absolute: an unknown-key error carries key paths only, while a type-mismatch error may quote the value. With the source opt-outs, a deployment pins its configuration to exactly the files it ships, every key of them decoded by a field. Rejected: a normative coercion rule set with a conformance suite; the opt-in's contract stays that one sentence. Mechanics: [config spec](../specs/config.md#decoding).

### Config Is a Constructor Parameter

A typed config section reaches a service as a constructor parameter, never through the context or a framework carrier (ADR-004). Rationale:

- Config may require different sections for each service (`*OrderConfig` vs `*DatabaseConfig`), which one carrier type cannot express
- Config is a startup snapshot (a reload replaces only the value of a section declared live, [ADR-020](020-reload-and-partial-config-reload.md#a-section-is-a-snapshot-unless-it-is-declared-live)), while the context carries runtime infrastructure and request metadata ([ADR-008](008-context-design.md#what-may-travel-in-a-context))
- Passing typed config explicitly via DI is more type-safe

## Rejected Alternatives

The section descriptor's own rejections are in [its section](#a-section-is-named-once-configsectiont).

| Alternative | Reason for rejection |
| --- | --- |
| Scalar getters (GetString/GetInt/GetBool) | Error-swallowing API, returns zero value, facilitates abuse. Distinct from a section's `Decode`, which returns `(T, error)` and decodes a whole section, not loose scalars |
| `Get(key) any` | Type-unsafe, `.(int)` assertion risk, a section's `Decode` and `Unmarshal` are sufficient |
| Whole-config `app.Config()` accessor | Returns the entire config object, encouraging runtime key-based access. `app.GetConfig(section)` stays composition-root-only, so typed config via DI remains the path into business code |
| `MustLoad` (panic on load) | `config.Load` performs I/O; its error must be handled. `MustGetConfig` panics only when decoding an already-loaded config |
| User-facing CoreConfig type | Server config is a framework-internal concern — user should not be forced to embed it |
| Root `WithConfigFiles` option | Duplicates `config.Load(config.WithFiles(...))` and expands root API surface |
| `WithoutAutoConfig` option | Weak practical need; `WithRawConfig` covers explicit control without adding another mode. An application that wants no bootstrap input passes a `RawConfig` of its own, and the record of the automatic load covers the need to see what was read |
| ASP.NET `IOptions<T>` pattern | Extra abstraction layer, simple DI is sufficient in Go |
| Global config instance | Makes multi-instance tests harder, independent Apps conflict |
| First-found-wins file discovery | An env-specific file would have to repeat every base key; cascade merge lets each layer carry only what it changes |
| Repurposing `WithPrefix("")` as the environment opt-out | An empty prefix removes the filter and matches every environment variable; reading it as "disable" would be a surprising reinterpretation. Disabling a source is a separate, explicit intent |
| Separate unknown-key and coercion strictness options | Two half-strict modes to explain, with no demonstrated demand |
| Sanitizing every decode error to value-free text | A brittle wrapper around mapstructure that destroys debuggability; the guarantee is scoped to unknown-key errors instead |
| Whole-config hot reload | Rejected in [ADR-020](020-reload-and-partial-config-reload.md): typed structs already injected through DI cannot observe the change |

## Consequences

**Positive:**

- Config access is end-to-end type-safe (struct → DI → constructor)
- String key appears only at the module boundary, in a single place
- Config errors are values — assertable in tests
- A deployment can pin its configuration to exactly the files it ships (source opt-outs + strict decoding)

**Negative:**

- DI registration is required for each config section (minimal boilerplate)
- RawConfig still exists — may appear as two APIs (mitigate: position as "bootstrap only," document accordingly)
- Module authors must know the section descriptor and its `Decode` binding
- Decoding relies on mapstructure: its string-to-basic-type hook and error texts (a type-mismatch error may quote the value) are part of the contract, and its weak coercion is under `WithWeakDecoding()`
- Every typed view must cover its whole section, since a key no field decodes is an error
