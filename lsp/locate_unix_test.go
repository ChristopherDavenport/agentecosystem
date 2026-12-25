//go:build unix

package lsp

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A go.work that is a FIFO is not waited on: the place's file system opens it
// without blocking, and what was opened is not a regular file.
func TestAGoWorkThatIsAFIFOIsNotWaitedOn(t *testing.T) {
	for name, git := range map[string]string{"at the repository's top": ".git/HEAD", "above it": "a/.git/HEAD"} {
		t.Run(name, func(t *testing.T) {
			ws := discoverPlace(t, git, "a/go.mod", "a/x.go")
			if err := syscall.Mkfifo(filepath.Join(ws.Root(), "go.work"), 0o600); err != nil {
				t.Skipf("mkfifo: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			opts := DiscoverOptions{Ecosystems: []string{"go"}}
			done := make(chan string, 1)
			go func() {
				pairs, _, err := Discover(ctx, ws, opts)
				p, ok, lerr := Locate(ctx, ws, "a/x.go", opts)
				if err != nil || lerr != nil || !ok {
					done <- "failed"
					return
				}
				done <- summary(pairs) + " " + summary([]Pair{p})
			}()
			select {
			case got := <-done:
				if got != "go:a go:a" {
					t.Fatalf("got %q", got)
				}
			case <-ctx.Done():
				t.Fatal("a FIFO was waited on")
			}
		})
	}
}
