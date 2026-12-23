package sqldb

import (
	"strings"
	"testing"
	"time"

	"github.com/uptrace/bun/dialect/mysqldialect"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	"github.com/uptrace/bun/schema"
)

func TestWithoutLiterals(t *testing.T) {
	const (
		pg = driverFamilyPostgres
		my = driverFamilyMySQL
		li = driverFamilySQLite
	)
	const leftOut = "\x00"
	cases := []struct {
		family     driverFamily
		text, want string
	}{
		{pg, `SELECT * FROM t WHERE a = 'x' AND b = 12`, `SELECT * FROM t WHERE a = ? AND b = ?`},
		{pg, `a = 'it''s' OR a = ''`, `a = ? OR a = ?`},
		{pg, `"users"."a""b" = E'x' AND t2.c3 = -4.5e+10::float8`, `"users"."a""b" = E? AND t2.c3 = -?::float8`},
		{pg, `x = $1 AND y #> '{a,1}' AND z = 0xFFab`, `x = $1 AND y #> ? AND z = ?`},
		{pg, `/* tag='x' */ SELECT 1`, `SELECT ?`},
		{pg, "naïve = 5 AND ş1 = 2", "naïve = ? AND ş1 = ?"},
		{my, "`a1` = \"x\" AND b = 'y'", "`a1` = ? AND b = ?"},
		{li, `"a" IN (1, 2,3) AND b IN ('u', X'ab')`, `"a" IN (?, ?,?) AND b IN (?, X?)`},
		{pg, "SELECT 1 -- it's", leftOut},
		{pg, `a = 'x\'`, leftOut},
		{pg, `a = $$it's$$`, leftOut},
		{pg, `a = $tag$it's$tag$`, leftOut},
		{pg, `a = 'open`, leftOut},
		{pg, `"open`, leftOut},
		{pg, `/* a /* b */ 'c' */ d`, leftOut},
		{pg, `/* open`, leftOut},
		{my, `SELECT 1 # it's`, leftOut},
		{my, `a = "x\"y"`, leftOut},
		{li, `[it's]`, leftOut},
		{driverFamilyUnknown, `SELECT 1`, leftOut},
	}
	for _, tc := range cases {
		got, ok := withoutLiterals(tc.family, tc.text)
		if !ok {
			got = leftOut
		}
		if got != tc.want {
			t.Errorf("%v %s\n got %q\nwant %q", tc.family, tc.text, got, tc.want)
		}
	}
}

// FuzzWithoutLiterals writes a value into a statement as Bun does for each
// database and checks that none of it stays.
func FuzzWithoutLiterals(f *testing.F) {
	for _, s := range []string{"plain", "it's", `\`, `\'`, `'' OR 1`, "--", "/*", "*/ x", "$$", "\"", "`", "#", "ş", "\n", "[", "\x00", "\xff'"} {
		f.Add(s, int64(len(s)))
	}
	dialects := map[driverFamily]schema.Dialect{
		driverFamilyPostgres: pgdialect.New(),
		driverFamilyMySQL:    mysqldialect.New(),
		driverFamilySQLite:   sqlitedialect.New(),
	}
	f.Fuzz(func(t *testing.T, s string, n int64) {
		for family, d := range dialects {
			gen := schema.NewQueryGen(d)
			for _, v := range []any{s, []byte(s), n, float64(n) / 3, time.Unix(n%1e9, 0)} {
				text := "a IN (" + string(gen.Append(nil, v)) + ") b"
				got, ok := withoutLiterals(family, text)
				if !ok {
					continue
				}
				switch strings.ReplaceAll(got, "-", "") {
				case "a IN (?) b", "a IN (X?) b", "a IN (NULL) b":
				default:
					// Bun writes an error in place of a string it refuses.
					if !strings.Contains(text, "?!(") {
						t.Errorf("%v: %q became %q", family, text, got)
					}
				}
			}
		}
	})
}
