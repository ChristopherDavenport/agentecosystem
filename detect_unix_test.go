//go:build unix

package agentecosystem_test

import (
	"path/filepath"
	"syscall"
	"testing"
)

// TestAProjectFIFOIsNoMarker holds Detect to marker files that are regular
// files: a FIFO of that name is not one, and nothing waits on it.
func TestAProjectFIFOIsNoMarker(t *testing.T) {
	root := rootWith(t, map[string]string{"sub/x": ""})
	for _, name := range []string{"go.mod", "sub/Cargo.toml"} {
		if err := syscall.Mkfifo(filepath.Join(root.Name(), filepath.FromSlash(name)), 0o600); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
	}
	if got, _ := detect(t, root, defaults(t)); len(got) != 0 {
		t.Errorf("Detect counted a FIFO: %q", got)
	}
}
