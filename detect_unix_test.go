//go:build unix

package agentecosystem_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/ChristopherDavenport/agentecosystem"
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

// TestAMarkerLinkedOutOfTheProjectIsNotFound holds Detect to the project: each
// shipped marker that is a link to a file outside it, or to a FIFO outside it
// (which an open would wait on), is not one, and neither is a marker in a
// directory outside that the project links to.
func TestAMarkerLinkedOutOfTheProjectIsNotFound(t *testing.T) {
	entries, err := agentecosystem.Shipped()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range entries {
		names = append(names, c.Detect...)
	}
	for _, tt := range []struct {
		name string
		make func(path string) error
	}{
		{"a file", func(p string) error { return os.WriteFile(p, []byte("x\n"), 0o600) }},
		{"a FIFO", func(p string) error { return syscall.Mkfifo(p, 0o600) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			outside := t.TempDir()
			root := rootWith(t, map[string]string{"sub/x": ""})
			for _, name := range names {
				target := filepath.Join(outside, name)
				if err := tt.make(target); err != nil {
					t.Skipf("%s: %v", tt.name, err)
				}
				for _, link := range []string{name, "sub/" + name} {
					if err := os.Symlink(target, filepath.Join(root.Name(), filepath.FromSlash(link))); err != nil {
						t.Skipf("symlink: %v", err)
					}
				}
			}
			if err := os.Symlink(outside, filepath.Join(root.Name(), "linked")); err != nil {
				t.Skipf("symlink: %v", err)
			}
			if got, _ := detect(t, root, defaults(t)); len(got) != 0 {
				t.Errorf("Detect counted a link out of the project: %q", got)
			}
		})
	}
}
