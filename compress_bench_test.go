package credo_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/credo-go/credo"
)

// BenchmarkCompress measures a compressed 4 KiB text response through the
// request executor, for each negotiated encoding.
func BenchmarkCompress(b *testing.B) {
	body := strings.Repeat("compressible response text, ", 4096/28)
	for _, enc := range []string{"gzip", "deflate"} {
		b.Run(enc, func(b *testing.B) {
			app, err := credo.New()
			if err != nil {
				b.Fatal(err)
			}
			app.UseCompress()
			app.GET("/", func(c *credo.Context) error {
				return c.Response().Text(http.StatusOK, body)
			})
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Accept-Encoding", enc)
			b.ReportAllocs()
			for b.Loop() {
				w := httptest.NewRecorder()
				app.ServeHTTP(w, r)
				if w.Header().Get("Content-Encoding") != enc {
					b.Fatalf("Content-Encoding = %q", w.Header().Get("Content-Encoding"))
				}
			}
		})
	}
}
