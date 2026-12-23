// Originally derived from Echo (https://github.com/labstack/echo),
// Copyright (c) 2024 LabStack, MIT licensed. Substantially modified for Credo;
// see the NOTICES file for full attribution.

package credo

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/credo-go/credo/internal/httpheader"
	internalproxy "github.com/credo-go/credo/internal/proxy"
	"github.com/credo-go/credo/validation"
)

// Request wraps *http.Request and provides request-side helpers:
// route parameters, query parameter shortcuts, and body/query binding.
//
// The request's current context is [Request.Context], the same as
// [Context.Context]: it shadows the embedded request's Context. Hand stdlib
// code the standard request through [Request.Std], which carries that
// context; the embedded *http.Request keeps the context it was built with and
// lags behind after a [Context.Set].
type Request struct {
	*http.Request

	// owner is the Context the request belongs to.
	owner *Context

	// app is a back-reference to the application, set when the Context is built.
	// Used for debug-mode bind warnings. Nil for externally created Requests.
	app *App

	// paramKeys/paramValues hold URL parameters populated during dispatch
	// as parallel slices in insertion order. Typical routes carry at most a
	// handful of parameters, so a linear scan beats a map; inside a Context
	// the slices start on paramKeyBuf and paramValueBuf, so a route with up
	// to four parameters allocates nothing for them. For host-scoped routes
	// they include both path params and host params (collisions are rejected
	// at registration).
	paramKeys     []string
	paramValues   []string
	paramKeyBuf   [4]string
	paramValueBuf [4]string

	// paramsMap is the lazily materialized view served by RouteParams.
	// Rebuilt from the slices when paramsMapValid is false.
	paramsMap      map[string]string
	paramsMapValid bool

	// encodedSlash reports that the matched catch-all's value holds a slash
	// that was sent as "%2F". Static serving refuses such a path.
	encodedSlash bool

	// cachedQuery is lazy-parsed from URL.Query() on first access, and parsed
	// again when URL.RawQuery is no longer cachedRawQuery, the text it was
	// parsed from: a rewrite before routing may change the query after a
	// middleware or a compression Skipper read it.
	cachedQuery    url.Values
	cachedRawQuery string

	// cachedScheme and cachedRealIP avoid repeated proxy-header parsing within
	// one request.
	cachedScheme    string
	cachedSchemeSet bool
	cachedRealIP    string
	cachedRealIPSet bool

	// multipartForm is the form BindBody parsed. The *http.Request it was
	// parsed on may be a copy (SetUser, a timeout or a stdlib middleware
	// installs one), which net/http never sees, so the executor removes the
	// form's temporary files itself (removeMultipartFiles).
	multipartForm *multipart.Form
}

// RouteParam returns the URL parameter value for name — a path parameter such
// as {id}, or, for host-scoped routes, a host parameter. It returns "" when
// the parameter is not present.
//
// RouteParam is the preferred accessor for single values; it never
// allocates:
//
//	id := c.Request().RouteParam("id")
//
// The value is percent-decoded exactly once by the router ("a%2Fb" arrives as
// "a/b" inside one segment); do not unescape it again.
//
// In an app mounted with [App.Mount], RouteParam returns that app's own route
// parameters. The parameters of the mount prefix are path values of the
// request: read them with [Request.PathValue].
//
// Unlike the map returned by [Request.RouteParams], the returned string is
// safe to retain after the request completes.
func (r *Request) RouteParam(name string) string {
	for i, k := range r.paramKeys {
		if k == name {
			return r.paramValues[i]
		}
	}
	return ""
}

// RouteParams returns all URL parameter key-value pairs.
// For host-scoped routes, host params and path params share the same namespace.
//
// The map is a read-only view, materialized lazily on first call: writes
// to it are not seen by [Request.RouteParam]. For single values, prefer
// [Request.RouteParam].
func (r *Request) RouteParams() map[string]string {
	if !r.paramsMapValid {
		if r.paramsMap == nil {
			r.paramsMap = make(map[string]string, len(r.paramKeys))
		} else {
			clear(r.paramsMap)
		}
		for i, k := range r.paramKeys {
			r.paramsMap[k] = r.paramValues[i]
		}
		r.paramsMapValid = true
	}
	return r.paramsMap
}

// resetRouteParams clears the parameter set before a dispatch.
// Backing storage is retained.
func (r *Request) resetRouteParams() {
	r.paramKeys = r.paramKeys[:0]
	r.paramValues = r.paramValues[:0]
	r.paramsMapValid = false
}

// addRouteParam appends one parameter. Dispatch-internal; uniqueness is
// guaranteed by registration-time validation (path/host collisions panic).
func (r *Request) addRouteParam(key, value string) {
	r.paramKeys = append(r.paramKeys, key)
	r.paramValues = append(r.paramValues, value)
}

// PathValue returns the route parameter for name, falling back to the
// embedded request's [http.Request.PathValue]. Prefer [Request.RouteParam]
// in new code.
//
// This shadow exists for stdlib muscle memory: Credo's dispatcher does not
// populate the embedded *http.Request's path values with a route's parameters
// (doing so would cost an allocation per request for data
// [Request.RouteParam] already serves), so without it
// c.Request().PathValue("id") would silently return "". The raw embedded
// request — as seen by middleware via [WrapStdMiddleware] — still carries
// none of them.
//
// The fallback is also how an app mounted with [App.Mount] reads the
// parameters of its mount prefix: Mount("/t/{tenant}", child) hands the child
// a request whose path values hold the tenant, so in the child
// PathValue("tenant") returns it, while [Request.RouteParam] knows the
// child's own route parameters only.
func (r *Request) PathValue(name string) string {
	for i, k := range r.paramKeys {
		if k == name {
			return r.paramValues[i]
		}
	}
	return r.Request.PathValue(name)
}

// QueryParam returns a query string parameter value by name.
// Returns "" if not present.
func (r *Request) QueryParam(name string) string {
	return r.query().Get(name)
}

// QueryValues returns every value of a query string parameter, in the order
// the query gives them: for ?tag=a&tag=b, QueryValues("tag") is ["a", "b"].
// It returns nil when the parameter is not present, and its first element is
// what [Request.QueryParam] returns.
//
// The slice is the one the request parsed its query into, shared with
// QueryParam and BindQuery; it must not be modified.
func (r *Request) QueryValues(name string) []string {
	return r.query()[name]
}

// Scheme reports the scheme the original client used: "http" or "https".
//
// If the request arrived over TLS directly, Scheme returns "https". Otherwise,
// when the immediate peer is a trusted proxy of the App ([WithTrustedProxies]),
// it is what the peer wrote to the scheme header: X-Forwarded-Proto, or the one
// [WithSchemeHeader] names. No other header is read, and an untrusted peer
// cannot influence the result.
//
// Only "http" and "https" are returned. A header value that is neither falls
// back to the underlying transport, and so does a header sent twice.
func (r *Request) Scheme() string {
	if r == nil {
		return "http"
	}
	if r.cachedSchemeSet {
		return r.cachedScheme
	}

	r.cachedScheme = r.proxyTrust().Scheme(r.Request)
	r.cachedSchemeSet = true
	return r.cachedScheme
}

// RealIP returns the address of the original client.
//
// When the immediate peer is a trusted proxy of the App ([WithTrustedProxies]),
// the address is read from one header: X-Forwarded-For, or the one
// [WithClientIPHeader] names. A proxy chain is walked from right to left,
// skipping trusted proxies, to the first address that is not one; an entry that
// is no address ends the walk at the last address reached. A header that names
// no client yields the peer's address, and an untrusted peer's headers are
// ignored.
//
// The returned value is an IP address without a port or zone, unless the peer
// itself has none: a peer connected through a Unix socket is "@", and an
// unparseable RemoteAddr is returned verbatim.
func (r *Request) RealIP() string {
	if r == nil {
		return ""
	}
	if r.cachedRealIPSet {
		return r.cachedRealIP
	}

	r.cachedRealIP = r.proxyTrust().RealIP(r.Request)
	r.cachedRealIPSet = true
	return r.cachedRealIP
}

// proxyTrust returns the App's proxy trust, nil (which trusts no peer) for a
// Request without an App.
func (r *Request) proxyTrust() *internalproxy.Trust {
	if r.app == nil {
		return nil
	}
	return r.app.proxyTrust
}

// query returns the parsed query values, caching the result for reuse
// within the same request until URL.RawQuery changes. The raw text decides,
// not the map: an empty query parses to an empty map that is not nil.
func (r *Request) query() url.Values {
	if r.cachedQuery == nil || r.cachedRawQuery != r.URL.RawQuery {
		r.cachedQuery = r.URL.Query()
		r.cachedRawQuery = r.URL.RawQuery
	}
	return r.cachedQuery
}

// BindBody decodes the request body into target based on the Content-Type header.
// Supported content types:
//   - application/json
//   - application/xml, text/xml (a target that declares XML names)
//   - application/x-www-form-urlencoded (uses "form" struct tags)
//   - multipart/form-data (uses "form" struct tags, including file fields)
//
// JSON bodies are decoded with encoding/json/v2 under strict semantics:
// exactly one JSON value is accepted — any content after it (a second
// document, or trailing garbage) fails the bind with
// [BindReasonTrailingData] (trailing whitespace is allowed) — and object
// members must be unique: a repeated member (including a case-variant
// repeat) fails with [BindReasonDuplicateField]. Member names keep v1's
// case-insensitive matching against struct fields.
//
// The client's Content-Type selects the decoder, so a target takes part in
// XML only when it was written for it: a struct with an XMLName field or an
// xml tag that names a field, its embedded structs included, a slice of one,
// or a type with its own UnmarshalXML. Any other target answers 415 to an XML
// body. encoding/xml does not read json tags: in a target that takes part, a
// field tagged json:"-" with no xml tag is a developer error, 500
// [CodeInvalidBindTarget]; tag it xml:"-", or give it an XML name.
//
// XML bodies are decoded with encoding/xml, and exactly one document is
// accepted: after the root element only white space, comments and
// processing instructions may remain, and anything else (a second element,
// text, a directive, malformed markup) fails the bind with
// [BindReasonTrailingData]. A repeated element keeps encoding/xml's meaning,
// since repetition is how XML spells a list: every occurrence is appended to
// a slice field, and the last one sets a field of another kind. An element
// or attribute the target has no field for is ignored, under
// [WithStrictBodies] too: strict bodies decide JSON members only.
//
// If target implements [validation.Validatable], Validate() is called
// automatically after successful decoding ("parse, don't validate"). A
// violation names its field as the client sent it: by the json tag for a JSON
// body, and by the form tag for a form or multipart body.
//
// Decode failures return a [*BindError] carrying a typed reason (400 Bad
// Request via the error pipeline). Exceeding the body-size limit returns
// 413 Request Entity Too Large; a body without a Content-Type, or with one
// that is not listed above, returns 415 Unsupported Media Type.
func (r *Request) BindBody(target any) error {
	// Developer-error guard, checked before any decoding so it cannot be
	// misreported as a client payload problem.
	if rv := reflect.ValueOf(target); rv.Kind() != reflect.Pointer || rv.IsNil() {
		return invalidBindTarget("bind target must be a non-nil pointer")
	}

	if r.Body == nil {
		return &BindError{Reason: BindReasonEmptyBody}
	}

	// Credo never decompresses implicitly: a transformed body that the
	// decompression feature (App.UseDecompress) has not unwrapped would
	// otherwise reach the decoder as opaque bytes and be misreported as a
	// syntax error.
	if coding := r.Header.Get("Content-Encoding"); !httpheader.IsIdentityContentCoding(coding) {
		return NewHTTPError(http.StatusUnsupportedMediaType, CodeUnsupportedContentEncoding).
			WithDetails(map[string]any{"encoding": coding})
	}

	ct := r.Header.Get("Content-Type")
	// source is the struct tag that names a violation's field: the tag the
	// decoder read. XML keeps the json names, as before.
	source := "json"

	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		// Malformed parameters must not hide a recognizable media type: fall
		// back to the bare type, trimmed and lowercased as RFC 9110 requires
		// for case-insensitive type/subtype matching.
		base, _, _ := strings.Cut(ct, ";")
		mediaType = strings.ToLower(strings.TrimSpace(base))
	}

	switch mediaType {
	case "":
		return r.missingContentType()

	case "application/json":
		dec := jsontext.NewDecoder(r.Body)
		// FormatDurationAsNano: json/v2 has no default time.Duration
		// representation and Go 1.27 ships without the `format:` tag, so
		// without this option any Duration field would fail every bind.
		// Durations decode as integer nanoseconds, as under encoding/json v1.
		opts := []jsonv2.Options{
			jsonv2.MatchCaseInsensitiveNames(true),
			jsonv1.FormatDurationAsNano(true),
		}
		if r.app != nil && r.app.strictBodies {
			opts = append(opts, jsonv2.RejectUnknownMembers(true))
		}
		if err := jsonv2.UnmarshalDecode(dec, target, opts...); err != nil {
			return jsonBindError(err)
		}
		// Enforce a single JSON value per body: after the first value only
		// whitespace may remain. ReadToken returns io.EOF for a clean end; a
		// second value or trailing garbage yields a token or a syntax error.
		if _, terr := dec.ReadToken(); !errors.Is(terr, io.EOF) {
			if he, ok := maxBytesHTTPError(terr); ok {
				return he
			}
			return &BindError{Reason: BindReasonTrailingData, Internal: terr}
		}

	case "application/xml", "text/xml":
		if err := checkXMLTarget(reflect.TypeOf(target).Elem(), mediaType); err != nil {
			return err
		}
		dec := xml.NewDecoder(r.Body)
		if err := dec.Decode(target); err != nil {
			return xmlBindError(err)
		}
		// Enforce a single document per body, as the JSON branch enforces a
		// single value: Decode returns at the root's end element and leaves
		// the rest of the body unread.
		if err := xmlTrailingData(dec); err != nil {
			return err
		}

	case "application/x-www-form-urlencoded":
		if err := r.ParseForm(); err != nil {
			return formBindError(err)
		}
		if err := decodeValues(target, r.PostForm, "form"); err != nil {
			return err
		}
		source = "form"

	case "multipart/form-data":
		if err := r.ParseMultipartForm(r.multipartMaxMemory()); err != nil {
			return formBindError(err)
		}
		// Recorded before decoding, so a decode or validation failure still
		// leaves the parsed files to the executor's cleanup.
		r.multipartForm = r.MultipartForm
		if err := decodeValues(target, url.Values(r.MultipartForm.Value), "form"); err != nil {
			return err
		}
		if err := bindMultipartFiles(target, r.MultipartForm.File); err != nil {
			return err
		}
		source = "form"

	default:
		return NewHTTPError(http.StatusUnsupportedMediaType).
			WithDetails(map[string]any{"content_type": mediaType})
	}

	return r.validateBoundTarget("BindBody", target, source)
}

// missingContentType answers a body whose Content-Type is missing or blank.
// The type is not guessed: a page on another site can send such a body without
// a CORS preflight, which the header a JSON client sends would cause. A request
// that has no body at all is an empty body, as it is with the header.
func (r *Request) missingContentType() error {
	if r.ContentLength < 0 { // chunked: only a read tells
		if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
			if he, ok := maxBytesHTTPError(err); ok {
				return he
			}
			return &BindError{Reason: BindReasonEmptyBody, Internal: err}
		}
	} else if r.ContentLength == 0 || r.Body == http.NoBody {
		return &BindError{Reason: BindReasonEmptyBody}
	}
	return NewHTTPError(http.StatusUnsupportedMediaType, codeContentTypeRequired).
		WithDetails(map[string]any{"content_type": ""})
}

// invalidBindTarget reports a developer error (nil or non-pointer bind
// target) as 500 with the reason logged, never as a client-facing 400.
func invalidBindTarget(reason string) error {
	return NewHTTPError(http.StatusInternalServerError, CodeInvalidBindTarget).
		WithInternal(errors.New(reason))
}

// maxBytesHTTPError detects a body-size-limit overrun (http.MaxBytesReader)
// anywhere in a decode error chain and maps it to 413 Request Entity Too
// Large. Size overruns keep their dedicated status instead of becoming a
// 400-class BindError.
func maxBytesHTTPError(err error) (*HTTPError, bool) {
	if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return NewHTTPError(http.StatusRequestEntityTooLarge).WithInternal(mbe), true
	}
	return nil, false
}

// jsonBindError maps an encoding/json/v2 decode failure to a typed
// [BindError] (or 413 for body-size overruns):
//
//   - io.EOF (empty or whitespace-only body) → empty_body
//   - jsontext.ErrDuplicateName → duplicate_field with the member's path
//   - jsonv2.ErrUnknownName (strict bodies only) → unknown_field with the
//     member's path
//   - other *jsontext.SyntacticError → syntax with the byte offset
//   - *jsonv2.SemanticError with a nil inner error (pure JSON-kind vs Go-type
//     clash) → type_mismatch with the expected JSON type term
//   - *jsonv2.SemanticError with an inner error (right JSON kind, failed
//     semantic conversion: time parse, TextUnmarshaler, overflow) →
//     invalid_value
//
// Unknown error shapes fall back to the syntax reason; the original error
// is always preserved as Internal for logging.
func jsonBindError(err error) error {
	if he, ok := maxBytesHTTPError(err); ok {
		return he
	}
	if errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return &BindError{Reason: BindReasonEmptyBody, Internal: err}
	}
	if errors.Is(err, jsontext.ErrDuplicateName) {
		be := &BindError{Reason: BindReasonDuplicateField, Internal: err}
		if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
			be.Field = jsonPointerToFieldPath(string(se.JSONPointer))
			be.Offset = se.ByteOffset
		}
		return be
	}
	if se, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return &BindError{Reason: BindReasonSyntax, Offset: se.ByteOffset, Internal: err}
	}
	// ErrUnknownName arrives wrapped in a *SemanticError with Err set, so it
	// must be recognised before the generic invalid_value branch below.
	if errors.Is(err, jsonv2.ErrUnknownName) {
		be := &BindError{Reason: BindReasonUnknownField, Internal: err}
		if sme, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
			be.Field = jsonPointerToFieldPath(string(sme.JSONPointer))
			be.Offset = sme.ByteOffset
		}
		return be
	}
	if sme, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		field := jsonPointerToFieldPath(string(sme.JSONPointer))
		if sme.Err != nil {
			return &BindError{
				Reason:   BindReasonInvalidValue,
				Field:    field,
				Offset:   sme.ByteOffset,
				Internal: err,
			}
		}
		return &BindError{
			Reason:   BindReasonTypeMismatch,
			Field:    field,
			Expected: jsonTypeName(sme.GoType),
			Offset:   sme.ByteOffset,
			Internal: err,
		}
	}
	return &BindError{Reason: BindReasonSyntax, Internal: err}
}

// xmlBindError maps an encoding/xml decode failure to a typed [BindError]
// (or 413 for body-size overruns).
func xmlBindError(err error) error {
	if he, ok := maxBytesHTTPError(err); ok {
		return he
	}
	if errors.Is(err, io.EOF) {
		return &BindError{Reason: BindReasonEmptyBody, Internal: err}
	}
	return &BindError{Reason: BindReasonSyntax, Internal: err}
}

// xmlTrailingData reads what follows the root element of an XML body that
// dec has decoded and refuses anything a document may not end with. XML's
// Misc production allows white space, comments and processing instructions
// there; a second element, character data, a directive and markup that does
// not parse are trailing data (or 413 for a body-size overrun).
func xmlTrailingData(dec *xml.Decoder) error {
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if he, ok := maxBytesHTTPError(err); ok {
				return he
			}
			return &BindError{Reason: BindReasonTrailingData, Internal: err, xmlBody: true}
		}
		var found string
		switch t := tok.(type) {
		case xml.Comment, xml.ProcInst:
			continue
		case xml.CharData:
			if isXMLSpace(t) {
				continue
			}
			found = "character data"
		case xml.StartElement:
			found = "the element <" + t.Name.Local + ">"
		case xml.Directive:
			found = "a directive"
		default:
			found = "markup"
		}
		return &BindError{
			Reason:   BindReasonTrailingData,
			Internal: errors.New("credo: bind: the XML body has " + found + " after its root element"),
			xmlBody:  true,
		}
	}
}

// isXMLSpace reports whether b is XML white space only: space, tab, carriage
// return and line feed (the S production).
func isXMLSpace(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\r', '\n':
		default:
			return false
		}
	}
	return true
}

// formBindError maps a form/multipart parse failure to a typed [BindError]
// (or 413 for body-size overruns).
func formBindError(err error) error {
	if he, ok := maxBytesHTTPError(err); ok {
		return he
	}
	return &BindError{Reason: BindReasonSyntax, Internal: err}
}

// BindQuery decodes URL query parameters into target using `query:"name"` struct tags.
// If target implements [validation.Validatable], Validate() is called automatically
// after successful decoding ("parse, don't validate"), and a violation names its
// field by the query tag.
//
// In debug mode, a warning is logged when the target does not implement Validatable.
func (r *Request) BindQuery(target any) error {
	if err := decodeValues(target, r.query(), "query"); err != nil {
		return err
	}
	return r.validateBoundTarget("BindQuery", target, "query")
}

// validateBoundTarget runs target's Validate and names its violations' fields
// by source, the struct tag the decoder read.
func (r *Request) validateBoundTarget(op string, target any, source string) error {
	if v, ok := target.(validation.Validatable); ok {
		return sourceFieldNames(v.Validate(), target, source)
	}
	if r.app.IsDebug() {
		r.app.logger.Warn(op+": target does not implement Validatable, skipping validation",
			"type", fmt.Sprintf("%T", target))
	}
	return nil
}

// multipartMaxMemory is the in-memory threshold BindBody passes to
// ParseMultipartForm; file parts beyond it are spilled to temporary files.
func (r *Request) multipartMaxMemory() int64 {
	if r.app != nil && r.app.multipartMaxMemory > 0 {
		return r.app.multipartMaxMemory
	}
	return defaultMultipartMaxMemory
}

// removeMultipartFiles removes the temporary files of the multipart forms
// this request holds: the one BindBody parsed and the one on the current
// *http.Request (a handler that called ParseMultipartForm or FormFile
// itself). net/http removes only the form of the request it created; a form
// parsed on a copy of that request is invisible to it. Removal errors are
// ignored, as net/http ignores them, and removing a form twice is harmless.
func (r *Request) removeMultipartFiles() {
	bound := r.multipartForm
	if bound != nil {
		r.multipartForm = nil
		_ = bound.RemoveAll()
	}
	if form := r.Request.MultipartForm; form != nil && form != bound {
		_ = form.RemoveAll()
	}
}

// handOverMultipartForm gives dst the multipart form parsed on src, a copy
// of dst that is about to be discarded, unless dst already has one. A layer
// that swaps the request for the duration of the chain calls it before
// restoring the original, so the form — and the duty to remove its temporary
// files — is not lost with the copy.
func handOverMultipartForm(dst, src *http.Request) {
	if dst != src && dst.MultipartForm == nil && src.MultipartForm != nil {
		dst.MultipartForm = src.MultipartForm
	}
}
