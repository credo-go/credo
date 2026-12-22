package appcall_test

import (
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/credo-go/credo"
	"github.com/credo-go/credo/internal/appcall"
)

func TestRun(t *testing.T) {
	owner := reflect.TypeFor[*strings.Builder]()
	if err := appcall.Run(owner, "load", func() error { return nil }); err != nil {
		t.Errorf("a call that succeeds: %v", err)
	}
	failed := errors.New("failed")
	if err := appcall.Run(owner, "load", func() error { return failed }); !errors.Is(err, failed) {
		t.Errorf("a call that fails: %v", err)
	}
	err := appcall.Run(owner, "load", func() error { panic(failed) })
	p, ok := errors.AsType[*credo.PanicError](err)
	if !ok || p.Type != owner || p.Phase != "load" || !errors.Is(err, failed) || !strings.Contains(p.Stack, "appcall_test.go") {
		t.Errorf("a panic: %#v", err)
	}
	err = appcall.Run(owner, "load", func() error { runtime.Goexit(); return nil })
	if err == nil || !strings.Contains(err.Error(), "load of *strings.Builder ended its goroutine") {
		t.Errorf("runtime.Goexit: %v", err)
	}
}
