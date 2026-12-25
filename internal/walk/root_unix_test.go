//go:build unix

package walk

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestNoOpenWaitsOnAFIFO holds RootFS and OpenDir to a directory that was
// swapped for a FIFO: each fails, and soon.
func TestNoOpenWaitsOnAFIFO(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "swapped"), 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	tests := []struct {
		name string
		open func() error
	}{
		{"RootFS", func() error {
			_, _, err := ReadEntries(RootFS(root), "swapped", 1)
			return err
		}},
		{"OpenDir", func() error {
			sub, err := OpenDir(root, "swapped")
			if err == nil {
				sub.Close()
			}
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() { done <- tt.open() }()
			select {
			case err := <-done:
				if err == nil {
					t.Error("a FIFO was read as a directory")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the open waited on the FIFO")
			}
		})
	}
}
