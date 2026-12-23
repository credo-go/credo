package credo_test

import (
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// bindRequest binds body into a T and answers 204; logs receives the records.
func bindRequest[T any](t *testing.T, contentType string, body io.Reader, logs *strings.Builder) *httptest.ResponseRecorder {
	t.Helper()
	app := mustNew(t, credo.WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
	app.POST("/in", func(c *credo.Context) error {
		var v T
		if err := c.Request().BindBody(&v); err != nil {
			return err
		}
		return c.Response().JSON(http.StatusOK, v)
	})
	r := httptest.NewRequest(http.MethodPost, "/in", body)
	if contentType != "none" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

// A body is never decoded by a guess: without a Content-Type it is refused,
// and a request without a body is an empty body.
func TestBindBody_MissingContentType(t *testing.T) {
	type input struct {
		Name string `json:"name"`
	}
	for _, ct := range []string{"none", "", "  ", "; charset=utf-8"} {
		for _, tt := range []struct {
			name string
			body io.Reader
			want int
			code string
		}{
			{"known length", strings.NewReader(`{"name":"a"}`), 415, `"code":"content_type_required"`},
			{"unknown length", io.MultiReader(strings.NewReader(`{"name":"a"}`)), 415, `"details":{"content_type":""}`},
			{"zero length", strings.NewReader(""), 400, `"code":"empty_body"`},
			{"unknown length, empty", io.MultiReader(), 400, `"code":"empty_body"`},
			{"no body", http.NoBody, 400, `"code":"empty_body"`},
		} {
			t.Run(ct+"/"+tt.name, func(t *testing.T) {
				w := bindRequest[input](t, ct, tt.body, &strings.Builder{})
				if w.Code != tt.want || !strings.Contains(w.Body.String(), tt.code) {
					t.Errorf("got %d %s, want %d with %s", w.Code, w.Body, tt.want, tt.code)
				}
			})
		}
	}
}

type xmlPlain struct {
	Name string `json:"name"`
	Role string `json:"-"`
}

type xmlOnlyExcluded struct {
	Name string
	Role string `xml:"-"`
}

type xmlNamed struct {
	XMLName xml.Name `json:"-"`
	Name    string   `json:"name"`
	Role    string   `json:"-" xml:"-"`
	Note    string   `json:"-" xml:"note"`
}

type xmlExposed struct {
	Name string `json:"name" xml:"name"`
	Role string `json:"-"`
}

type xmlBase struct {
	ID   string `xml:"id"`
	Next *xmlBase
}

type xmlEmbeds struct {
	xmlBase
	Name string
}

type xmlExposedDeep struct {
	Name  string `xml:"name"`
	Lines []*struct {
		SKU   string
		Price int `json:"-"`
	} `xml:"line"`
}

type xmlExposedEmbedded struct {
	Name     string `xml:"name"`
	xmlPlain `json:"-"`
}

type xmlOuter struct{ Named xmlNamed }

type xmlSelf struct{ Got string }

func (s *xmlSelf) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	return d.DecodeElement(&s.Got, &start)
}

type xmlHoldsSelf struct {
	Self xmlSelf `xml:"self"`
}

// The target decides whether it takes part in XML, since the client chooses
// the decoder: a type written for JSON is not filled by the names of its Go
// fields.
func TestBindBody_XMLTarget(t *testing.T) {
	const doc = `<doc><Name>a</Name><name>a</name><Role>admin</Role><id>7</id><self>s</self></doc>`
	tests := []struct {
		name string
		bind func(t *testing.T, ct, body string, logs *strings.Builder) *httptest.ResponseRecorder
		want int
		log  string
	}{
		{"no xml tag", bindXML[xmlPlain], 415, "credo_test.xmlPlain declares no XML names, so an XML body does not bind into it; to accept one, add an XMLName field or name its fields with xml tags"},
		{"only an excluded field", bindXML[xmlOnlyExcluded], 415, "declares no XML names"},
		{"a named type in a field", bindXML[xmlOuter], 415, "declares no XML names"},
		{"a scalar", bindXML[string], 415, "declares no XML names"},
		{"an interface", bindXML[any], 415, "declares no XML names"},
		{"XMLName", bindXML[xmlNamed], 200, ""},
		{"a slice", bindXML[[]xmlNamed], 200, ""},
		{"an embedded struct's tag, self-referential", bindXML[xmlEmbeds], 200, ""},
		{"its own UnmarshalXML", bindXML[xmlSelf], 200, ""},
		{"a field with its own UnmarshalXML", bindXML[xmlHoldsSelf], 200, ""},
		{"exposed field", bindXML[xmlExposed], 500, `field Role of credo_test.xmlExposed is tagged json:\"-\", which encoding/xml does not read, so an XML body would set it; tag it xml:\"-\", or give it an XML name`},
		{"exposed nested field", bindXML[xmlExposedDeep], 500, "field Lines.Price of"},
		{"exposed embedded struct", bindXML[xmlExposedEmbedded], 500, "field xmlPlain of"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, ct := range []string{"application/xml", "text/xml; charset=utf-8"} {
				var logs strings.Builder
				w := tt.bind(t, ct, doc, &logs)
				if w.Code != tt.want {
					t.Fatalf("%s: status = %d %s, want %d\n%s", ct, w.Code, w.Body, tt.want, logs.String())
				}
				switch w.Code {
				case http.StatusUnsupportedMediaType:
					media, _, _ := strings.Cut(ct, ";")
					if want := `"details":{"content_type":"` + media + `"}`; !strings.Contains(w.Body.String(), want) {
						t.Errorf("body = %s, want %s", w.Body, want)
					}
				case http.StatusInternalServerError:
					if !strings.Contains(w.Body.String(), "invalid_bind_target") || strings.Contains(w.Body.String(), "Role") {
						t.Errorf("body = %s, want the code alone", w.Body)
					}
					if !strings.Contains(logs.String(), tt.log) {
						t.Errorf("log = %s, want %q", logs.String(), tt.log)
					}
				}
			}
		})
	}
}

func bindXML[T any](t *testing.T, ct, body string, logs *strings.Builder) *httptest.ResponseRecorder {
	t.Helper()
	return bindRequest[T](t, ct, strings.NewReader(body), logs)
}

// The refusal's cause, for a developer who meets the 415, names the type and
// the remedy.
func TestBindBody_XMLTargetErrorNamesRemedy(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("<a/>"))
	r.Header.Set("Content-Type", "application/xml")
	var v xmlPlain
	err := credo.NewContext(httptest.NewRecorder(), r).Request().BindBody(&v)
	if want := "credo_test.xmlPlain declares no XML names, so an XML body does not bind into it; " +
		"to accept one, add an XMLName field or name its fields with xml tags"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// The other decoders still leave a json:"-" field alone.
func TestBindBody_ExcludedFieldAcrossDecoders(t *testing.T) {
	type in struct {
		Name string `json:"name" form:"name" xml:"name"`
		Role string `json:"-" xml:"-"`
	}
	for ct, body := range map[string]string{
		"application/json":                  `{"name":"a","Role":"admin","-":"admin"}`,
		"application/xml":                   `<in><name>a</name><Role>admin</Role></in>`,
		"application/x-www-form-urlencoded": `name=a&Role=admin&-=admin`,
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", ct)
		var v in
		if err := credo.NewContext(httptest.NewRecorder(), r).Request().BindBody(&v); err != nil || v.Name != "a" || v.Role != "" {
			t.Errorf("%s: %+v, %v", ct, v, err)
		}
	}
}
