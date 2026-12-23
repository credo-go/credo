package credo_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

type SelfEmbed struct {
	Name string `form:"name" query:"name" json:"name"`
	*SelfEmbed
}

type MutualA struct {
	A string `form:"a" query:"a"`
	*MutualB
}

type MutualB struct {
	B string `form:"b" query:"b"`
	*MutualA
}

func TestBind_SelfEmbeddingType(t *testing.T) {
	if inSubprocess(t) {
		return
	}
	bind := func(t *testing.T, form bool, target any) {
		t.Helper()
		app := mustNew(t)
		app.POST("/", func(c *credo.Context) error {
			if form {
				return c.Request().BindBody(target)
			}
			return c.Request().BindQuery(target)
		})
		const values = "name=x&a=1&b=2"
		req := httptest.NewRequest(http.MethodPost, "/?"+values, strings.NewReader(values))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
	}
	for _, form := range []bool{true, false} {
		var s SelfEmbed
		bind(t, form, &s)
		if s.Name != "x" || s.SelfEmbed != nil {
			t.Errorf("form=%v: got %+v, want the outer name alone", form, s)
		}
		var m MutualA
		bind(t, form, &m)
		if m.A != "1" || m.MutualB == nil || m.B != "2" || m.MutualB.MutualA != nil {
			t.Errorf("form=%v: got %+v, want a and b, one level deep", form, m)
		}
	}
}

type Embedded struct {
	Secret string `form:"secret" query:"secret"`
}

func TestBind_ExcludedEmbeddedStruct(t *testing.T) {
	type byValue struct {
		Name     string `form:"name"`
		Embedded `form:"-"`
	}
	type byPointer struct {
		Name      string `form:"name"`
		*Embedded `form:"-"`
	}
	var v byValue
	var p byPointer
	for _, target := range []any{&v, &p} {
		app := mustNew(t)
		app.POST("/", func(c *credo.Context) error { return c.Request().BindBody(target) })
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("name=x&secret=s"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		app.ServeHTTP(httptest.NewRecorder(), req)
	}
	if v.Name != "x" || v.Secret != "" {
		t.Errorf("value embed: %+v, want the excluded struct untouched", v)
	}
	if p.Name != "x" || p.Embedded != nil {
		t.Errorf("pointer embed: %+v, want the excluded struct untouched", p)
	}
}
