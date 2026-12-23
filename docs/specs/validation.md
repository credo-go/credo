# Validation Spec

**Status:** Implemented (beta) **Package:** `validation/` **ADR:** [ADR-011](../adr/011-validation-strategy.md) **Guide:** [Getting started](../guides/getting-started.md#validation), [Error handling guide](../guides/error-handling.md#validation-and-bind-failures) **Sources:** ozzo-validation (MIT), Goyave (MIT, topic-based file grouping), govy (design inspiration only, no code adapted)

> **Normative:** the sections [API Surface](#api-surface) and [Error Format](#error-format). The others illustrate the contract or describe current behaviour, which is not guaranteed.

## Overview

Credo uses **programmatic-only** validation with **generic type-safe rules** and compile-time safe pointer-based field references. No struct tags for rule definition. Reflection limited to field name extraction (cached). Integrated with Context via the "Parse, don't validate" pattern.

This spec owns the `validation` package contract: the rule interface, the built-in rules, the rule-error contract and the error types. Package `validation` depends only on the standard library; the root package depends on it. The error pipeline that classifies a validation error as 422 is [ADR-009](../adr/009-handler-and-error-handling.md)'s; message-key resolution is in the [i18n spec](i18n.md).

## Philosophy: Parse, Don't Validate

Validation is part of parsing, not a separate step. When the target of `ctx.Request().BindBody(&input)` or `BindQuery` implements `Validatable`, `Validate()` runs right after decoding, so the handler only receives data that has already been validated ([ADR-008](../adr/008-context-design.md#parse-dont-validate)):

```go
// package validation
type Validatable interface {
    Validate() error
}
```

`Validate` takes no `context.Context`: it checks a decoded value, and a context would invite I/O into it — a uniqueness check belongs to the service ([stateless boundary](#validation-boundary--stateless-only)). A context-taking interface could be added beside `Validatable` later without a break, as ozzo-validation v4 added `ValidatableWithContext`; nothing is reserved for it ([ADR-011](../adr/011-validation-strategy.md#validatable-interface)).

## API Surface

### Rule Interface (generic foundation)

```go
// validation/rule.go
type Rule[T any] interface {
    Validate(value T) error
}
```

`Rule[T]` is generic — the type parameter `T` matches the field type. This provides compile-time type safety: applying a `Rule[int]` to a `*string` field is a compiler error, not a runtime panic.

### FieldRules (type-erased container)

```go
// validation/rule.go
type FieldRules interface {
    validate(structPtr any) error
}
```

`FieldRules` is a non-generic interface returned by `Field[T]`. It erases the type parameter so that `ValidateStruct` can accept fields of different types in a single variadic call.

### ValidateStruct + Field (ozzo-inspired, pointer-based field refs)

```go
// validation/rule.go
func ValidateStruct(structPtr any, fields ...FieldRules) error

func Field[T any](fieldPtr *T, rules ...Rule[T]) FieldRules
```

`ValidateStruct` treats a nil pointer as valid and panics on a non-pointer or a pointer to a non-struct (a programming error).

**Two layers of compile-time safety**:

1. `&c.Name` — Go compiler checks the field exists on the struct.
2. `Rule[T]` — Go compiler checks the rule type matches the field type.

```go
type CreateUserInput struct {
    Name  string `json:"name"`
    Email string `json:"email"`
    Age   int    `json:"age"`
}

func (c *CreateUserInput) Validate() error {
    return validation.ValidateStruct(c,
        validation.Field(&c.Name, validation.Required[string](), validation.Length(2, 100)),
        validation.Field(&c.Email, validation.Required[string](), validation.Email()),
        validation.Field(&c.Age, validation.Required[int](), validation.Min(18)),
    )
}

// COMPILER ERRORS — caught before runtime:
validation.Field(&c.Name, validation.Min(18))   // ✗ *string ≠ Rule[int]
validation.Field(&c.Age, validation.Email())    // ✗ *int ≠ Rule[string]
```

### Built-in Rules (topic-based grouping)

```
validation/
├── rule.go             Rule[T] interface, FieldRules, ValidateStruct, Field[T], Validatable
├── errors.go           Violation, Violations (JSON marshaling, Unwrap), NewViolation
├── string_rules.go     Required[T], Email, URL, UUID, Regex, Length
├── numeric_rules.go    Min, Max, Between
├── collection_rules.go NotEmptySlice, NotEmptyMap, SliceLength, MapLength, Each, When, NilSafe
├── date_rules.go       DateBefore, DateAfter
├── file_rules.go       MaxFileSize, AllowedMimeTypes, AllowedExtensions
├── common_rules.go     In, NotNil, By (inline custom)
└── doc.go
```

**Rule semantics**: the format rules (`Email`, `URL`, `UUID`, `Regex`) and `Length` pass an empty string, the date rules pass the zero time, and the file rules pass a nil file header, so presence comes from `Required` (or `NotEmptySlice`/`NotEmptyMap`, `NotNil`). `Min`, `Max` and `Between` compare every value, zero included. `Length` counts runes, not bytes. Every rule of a field runs, and each failure is a separate violation: in the `CreateUserInput` example above, an age of 0 yields both `required` and `min`. Per-rule detail is in the godoc.

**Single package model**: All types, functions, and rules live in the `validation` package. There is no `validation/rule` sub-package. For concise examples, use an import alias:

```go
import v "github.com/credo-go/credo/validation"

v.ValidateStruct(c,
    v.Field(&c.Name, v.Required[string](), v.Length(2, 100)),
)
```

**Numbers**: `Min`, `Max` and `Between` fail for NaN, which compares false with every bound.

**Required vs NotEmpty**: `Required[T]` accepts any comparable type and fails on its zero value. A `time.Time` is zero when its `IsZero` says so, whatever its offset. Its `comparable` constraint excludes slices and maps by language rules. `NotEmptySlice[E]()` and `NotEmptyMap[K, V]()` are their counterparts: they fail when the collection is nil or has length zero (error code `not_empty`). The check is `len`-based — no reflection, consistent with the zero-reflection rule execution policy.

**Size of a collection**: `SliceLength[E](min, max)` and `MapLength[K, V](min, max)` bound the number of elements, inclusive, as `Length` bounds a string's runes. A nil or empty collection passes, so presence is `NotEmptySlice` or `NotEmptyMap` beside it. A failure has the code `count`, the message `must have between <min> and <max> items`, and `min` and `max` as its parameters. On one field with `Each`, the count is reported once under the field's name and each element's failure under its index.

### Custom Rules

A custom rule reports a client-visible failure with `validation.NewViolation(code, message string) *Violation`; the field path is filled in by `Field`, as for the built-in rules.

```go
// Option 1: Implement Rule[T] interface
type CountryCode struct{}

func (r CountryCode) Validate(value string) error {
    if !isValidCountryCode(value) {
        return validation.NewViolation("country_code", "must be a valid country code")
    }
    return nil
}

// Usage: validation.Field(&c.Country, validation.Required[string](), CountryCode{})

// Option 2: Inline with validation.By[T]()
validation.Field(&c.Code, validation.By(func(code string) error {
    if len(code) != 2 {
        return validation.NewViolation("country_code", "must be a 2-letter code")
    }
    return nil
}))
```

### Rule Errors

The type of a rule's error decides whether the client sees it. The type is found the way the error pipeline finds it, through the error's chain, so a `*Violation` wrapped with `fmt.Errorf("…: %w", …)` is still a violation:

| A rule returns | Validation | Response (default pipeline) |
| --- | --- | --- |
| `*Violation` or `validation.Violations` | continues; the error is a violation of the field | 422 `validation_failed`, the rule's code and message in `violations[]` |
| any other error | stops at once; the error leaves `ValidateStruct`, `Validate` and `BindBody`/`BindQuery` unchanged | classified like any handler error ([ADR-009](../adr/009-handler-and-error-handling.md)): a plain error is a 500 with the default message, its text logged, not rendered; a fault keeps its mapped status (`store`'s unavailable kind → 503) |

An internal error stops validation everywhere it can arise: `ValidateStruct` returns it without collecting the remaining fields, and nested `Validatable` fields, `Each`, `When` and `NilSafe` pass it on unchanged, so a rule's internal failure never turns into a violation at any depth. Rationale and the rejected alternative: [ADR-011](../adr/011-validation-strategy.md#rule-errors-client-messages-and-internal-failures).

### Validation Boundary — Stateless Only

`Validate()` handles **all validation that can be determined from the struct fields alone** — this includes both format checks and pure business rules:

- **Format**: required, email, length, regex, UUID, URL
- **Cross-field business rules**: "end date must be after start date", "card number required when payment method is card", "discount <= 50%"

These are all **stateless** — they depend only on the payload, require no external state, and are deterministic.

**Stateful validation** (anything requiring I/O) belongs in the **service layer**:

- Uniqueness checks (DB query)
- Referential integrity (does this product ID exist?)
- Balance/quota verification (DB query)
- External service calls (payment gateway, API key validation)

This separation ensures:

- `Validate()` is fast, deterministic, and testable without mocks.
- Service-layer validation has access to repositories and context.
- Error handling is cleanly separated (422 for validation, 409/403 for stateful).

```go
// ✗ WRONG — I/O in Validate()
func (c *CreateUserInput) Validate() error {
    // Don't do this — stateful checks belong in the service layer
    db.QueryRow("SELECT EXISTS(...)", c.Email)
}

// ✓ CORRECT — stateless validation in Validate()
type Order struct {
    Email     string    `json:"email"`
    Quantity  int       `json:"quantity"`
    StartDate time.Time `json:"start_date"`
    EndDate   time.Time `json:"end_date"`
}

func (o *Order) Validate() error {
    return validation.ValidateStruct(o,
        validation.Field(&o.Email, validation.Required[string](), validation.Email()),
        validation.Field(&o.Quantity, validation.Min(1)),
        // Cross-field business rule — pure, no I/O
        validation.Field(&o.EndDate,
            validation.When(!o.StartDate.IsZero(), validation.DateAfter(o.StartDate)),
        ),
    )
}

// Stateful checks belong in the service layer
func (s *OrderService) Create(ctx context.Context, input Order) error {
    exists, err := s.repo.EmailExists(ctx, input.Email)
    if err != nil {
        return fmt.Errorf("check email: %w", err)
    }
    if exists {
        return fault.New(fault.KindAlreadyExists, "email_exists") // 409, code email_exists
    }
    // ...
}
```

A service names a code of its own without naming a transport status: it returns a `fault.Error`, as the example does, whose kind gives the status ([ADR-009](../adr/009-handler-and-error-handling.md#one-error-channel-keys-messages-and-fault-codes)). `HTTPError` stays for what only the HTTP boundary knows.

### Conditional Validation

```go
func (p *Payment) Validate() error {
    return validation.ValidateStruct(p,
        validation.Field(&p.CardNumber,
            validation.When(p.Method == "card",
                validation.Required[string](), validation.Length(13, 19),
            ),
        ),
        validation.Field(&p.IBAN,
            validation.When(p.Method == "bank",
                validation.Required[string](), validation.Length(15, 34),
            ),
        ),
    )
}
```

`When`'s rules are built eagerly: Go evaluates them before `When` sees its condition, so a rule argument must not dereference what the condition guards (`When(o.StartDate != nil, DateAfter(*o.StartDate))` panics on a nil `StartDate`); use a value field or check inside a `validation.By` closure.

### PATCH / Partial Update Support

For PATCH requests, input structs use pointer fields to distinguish "not sent" (nil) from "sent as empty". `NilSafe` wraps rules to skip validation when the pointer is nil:

```go
type UpdateUserInput struct {
    Name  *string `json:"name"`   // pointer = optional field
    Email *string `json:"email"`
}

func (u *UpdateUserInput) Validate() error {
    return validation.ValidateStruct(u,
        validation.Field(&u.Name, validation.NilSafe(validation.Length(2, 100))),
        validation.Field(&u.Email, validation.NilSafe(validation.Email())),
    )
}
```

`NilSafe[T](rules ...Rule[T]) Rule[*T]` — when the pointer is nil, validation is skipped. When non-nil, the value is unwrapped and inner rules execute.

### Nested Struct Validation

```go
type Address struct {
    Street string `json:"street"`
    City   string `json:"city"`
}

func (a *Address) Validate() error {
    return validation.ValidateStruct(a,
        validation.Field(&a.Street, validation.Required[string]()),
        validation.Field(&a.City, validation.Required[string]()),
    )
}

type CreateUserInput struct {
    Name    string   `json:"name"`
    Address Address  `json:"address"`
    Billing *Address `json:"billing"` // optional object
}

func (c *CreateUserInput) Validate() error {
    return validation.ValidateStruct(c,
        validation.Field(&c.Name, validation.Required[string]()),
        validation.Field(&c.Address), // Address.Validate() called automatically
        validation.Field(&c.Billing), // valid when omitted, validated when set
    )
}
```

When a field's value implements `Validatable`, `ValidateStruct` calls its `Validate()` once the field's rules pass (a field with no rules passes them), enabling recursive nested validation; its violations carry the field's name as their prefix (`address.city`, `billing.street`).

- **A nil pointer or nil interface is valid**, and its `Validate` is not called: a request that omits an optional object passes, as in ozzo-validation, the engine's source. Presence is what `NotNil` and `Required` check.
- **A struct field's `Validate` runs on the field itself**, through the field's own pointer, so what a pointer-receiver `Validate` normalizes (trimming, lower-casing) is kept in the bound value, as the bind target's own `Validate` does; no copy is made. A value-receiver `Validate` sees the field's value.
- **A nested value's `Validate` runs after its field's rules.** A field with rules runs its value's `Validate` once the rules pass, as ozzo-validation does, so `validation.Field(&c.Billing, validation.NotNil[Address]())` checks that the billing address is present and then validates it. A field whose rules fail reports their violations only and does not run `Validate`; a nil value reports only `NotNil`'s violation. One `Field` per value carries its rules: a second `Field` on the same value runs its `Validate` again and reports its violations twice.

### Limits

One validation reports at most 100 violations. When it finds more, it stops and the list ends with one entry of code `too_many_violations`, an empty `field` and the limit as its `max` parameter; a rule after that point does not run, so an internal error it would have returned is not reached. A field path longer than 1 KiB keeps its innermost part behind `…`. The limits are fixed ([ADR-011](../adr/011-validation-strategy.md#the-violation-list-is-bounded)).

`Each` does not run once an earlier rule of the same field, or of the same `When` or `NilSafe`, failed, so the size rule goes first and a list it refuses is not walked:

```go
validation.Field(&r.Tags, validation.SliceLength[string](1, 100), validation.Each(validation.Length(2, 50)))
```

### Slices and Arrays of Structs

A slice or array of structs is validated like a nested struct: an element that is `Validatable`, or a struct reachable by pointer, is validated, and its violations carry the index in `Each`'s form, `items[0].name`. An `Each` rule on the same field still runs, unless a rule before it on the field failed, and the two never report one violation twice: the elements are validated once the field's rules pass, so a failing `Each` reports its own violations only. A nil element is valid, as a nil nested pointer is, and a slice type with a `Validate` of its own is validated by it rather than element by element.

```go
type CreateOrderInput struct {
    Items []LineItem `json:"items"` // each LineItem's Validate runs; violations name items[i].field
}

func (o *CreateOrderInput) Validate() error {
    return validation.ValidateStruct(o,
        validation.Field(&o.Items, validation.NotEmptySlice[LineItem]()), // non-empty, then each element
    )
}
```


## Error Format

Validation errors are classified as 422 by the framework's internal error pipeline and rendered in the [default error envelope](../adr/009-handler-and-error-handling.md#default-error-envelope) (or by a configured `ErrorRenderer`):

```json
{
    "success": false,
    "error": {
        "code": "validation_failed",
        "message": "Validation Failed",
        "violations": [
            {"field": "name", "code": "length", "message": "must be between 2 and 100 characters", "params": {"min": 2, "max": 100}},
            {"field": "email", "code": "email", "message": "must be a valid email address"},
            {"field": "age", "code": "min", "message": "must be at least 18", "params": {"min": 18}}
        ]
    }
}
```

An explicitly constructed `HTTPError` wins over validation errors wrapped inside it: `credo.NewHTTPError(409, "tenant_conflict").WithInternal(vErrs)` renders 409 `tenant_conflict`, not 422 `validation_failed`; only validation errors that no `HTTPError` wraps take the 422 above. See [ADR-009](../adr/009-handler-and-error-handling.md#an-explicit-status-wins).

### Error Types

```go
// validation/errors.go

// MessageKey is a catalog key, never rendered as text; the root aliases it
// as credo.MessageKey.
type MessageKey string

// Violation is one entry of an error response's violations list.
type Violation struct {
    Field      string         `json:"field"`
    Code       string         `json:"code"`
    Message    string         `json:"message"`
    MessageKey MessageKey     `json:"-"`              // optional catalog key
    Params     map[string]any `json:"params,omitempty"` // sent to clients
}

func (e *Violation) Error() string

// NewViolation builds a client-visible failure for a custom rule or a By function.
func NewViolation(code, message string) *Violation

// Violations is the list of violations a validation found.
type Violations []Violation

func (e Violations) Error() string  // implements error interface
func (e Violations) MarshalJSON() ([]byte, error)
func (e Violations) MarshalJSONTo(enc *jsontext.Encoder) error
func (e Violations) Unwrap() []error
```

The types are named for what they carry, the entries of the wire's `violations` array ([ADR-011](../adr/011-validation-strategy.md#error-format)): a `validation.Violation` is one of them, and the name stays true when the error pipeline puts a bind failure, which no rule produced, in the same type (`ErrorInfo.Violations`).

`Violation.MessageKey` has the type `MessageKey`, declared in this package, `type MessageKey string`, and aliased by the root as `credo.MessageKey`, so a violation's key and an `HTTPError`'s are one type and a key computed as a `string` converts. A key is a catalog key, never text: a key the catalog lacks falls back to the rule's message, never to the key ([i18n spec](i18n.md#message-key-resolution)).

`Code` is the stable rule identity. `MessageKey`, when present, is an exact catalog key and is never serialized. `Params` provides template data and is sent to clients, so a custom rule never puts internal or sensitive values in it. `Violations.Unwrap` returns the individual failures, which lets `errors.As` find a single `*Violation` through any wrapping.

`Field` is the stable technical path on the wire, for frontend form-input matching, and names the field as the client sent it: the `json` name for a JSON body, the `form` name for a form or multipart body, and the `query` name for `BindQuery`, or the Go field name when the tag gives none. A field promoted from an embedded struct is named at the outer level, whether the struct's type is exported or not, and so is one promoted through an embedded pointer to an exported struct type, looked up in the pointee; an embedded pointer to an unexported struct type is skipped, as `encoding/json` and the binder skip it, so a rule on one of its fields reports an empty field. A nested field joins the names of its source with `.`, and a slice element adds `[i]` (`address.city`, `items[0].name`). The engine names a field by its `json` tag, since `Validate` takes no source; `BindBody` and `BindQuery` rename the violations the target's `Validate` returns, a `validation.Violations` or a `*Violation`, to the tags of the source they decoded, segment by segment along the target's type. A segment past an interface or a map key, a name no field has, and a violation inside an error `Validate` wraps keep the `json` names, and so does an XML body. The rename runs only when validation fails, and its tables are cached per type, so field-name reflection stays on the cold path. A violation's field is the key of the i18n field names, so a form or query field takes its source name there too.

Translation happens in the error pipeline, never in the validation engine, and never changes the wire `field`; see the i18n spec's [message-key resolution](i18n.md#message-key-resolution) and [field display names](i18n.md#validation-bind-and-fields).

## Design Decisions

Rationale for programmatic-only rules, generic `Rule[T]`, pointer field references, auto-validation through `Validatable`, topic-based grouping and the absence of `ValidateBody`/`ValidateQuery` on Route is in [ADR-011](../adr/011-validation-strategy.md).

- **i18n-ready `Violation`** — `Code` + `Params` fields enable translation without breaking changes. Default English messages work out of the box. Translation strategy: [ADR-013](../adr/013-internationalization.md).
- **No fluent builder** — `Rule[T]` is the substrate; helpers a fluent layer would make obsolete (such as a `RequiredField` shorthand) are not added ([ADR-011](../adr/011-validation-strategy.md#no-fluent-builder-deferred)).
