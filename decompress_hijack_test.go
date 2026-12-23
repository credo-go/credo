package credo_test

import (
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/credo-go/credo"
)

func TestUseDecompress_HijackedConnection(t *testing.T) {
	if inSubprocess(t) {
		return
	}
	app := mustNew(t)
	app.UseDecompress()
	read := make(chan string, 16)
	app.GET("/ws", func(c *credo.Context) error {
		conn, rw, err := c.Response().Hijack()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			line, _ := rw.ReadString('\n')
			read <- line
		}()
		return nil
	})
	srv := httptest.NewServer(app)
	defer srv.Close()
	for range 16 {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(conn, "GET /ws HTTP/1.1\r\nHost: x\r\nContent-Encoding: gzip\r\nContent-Length: 100\r\n\r\n")
		_, _ = conn.Write([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 0xff})
		time.Sleep(10 * time.Millisecond)
		// The connection is the application's: what the client sends next
		// reaches its reader.
		fmt.Fprint(conn, "after the upgrade\n")
		select {
		case line := <-read:
			if !strings.HasSuffix(line, "after the upgrade\n") {
				t.Fatalf("the application read %q", line)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the application's reader got nothing")
		}
		conn.Close()
	}
}
