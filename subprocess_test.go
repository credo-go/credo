package credo_test

import (
	"os"
	"os/exec"
	"testing"
)

// inSubprocess runs body in a child process, for a defect that ends the
// process it happens in. It returns true in the parent, which is done.
func inSubprocess(t *testing.T) bool {
	t.Helper()
	const env = "CREDO_TEST_SUBPROCESS"
	if os.Getenv(env) == t.Name() {
		return false
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), env+"="+t.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		if len(out) > 1500 {
			out = out[:1500]
		}
		t.Fatalf("child process: %v\n%s", err, out)
	}
	return true
}
