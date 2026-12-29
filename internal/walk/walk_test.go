package walk

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func tree(names ...string) fs.FS {
	m := fstest.MapFS{}
	for _, n := range names {
		m[n] = &fstest.MapFile{}
	}
	return m
}

// What a bound leaves out is what lies deepest, wherever its name sorts.
func TestTheLeastDeepAreFoundFirst(t *testing.T) {
	names := []string{"z/go.mod", "m/n/go.mod"}
	for i := range 50 {
		names = append(names, fmt.Sprintf("a/runs/%02d/x/go.mod", i))
	}
	found, rep, err := Walk(context.Background(), tree(names...), []string{"go"}, Options{MaxDirs: 10})
	if err != nil || !rep.DirsCut {
		t.Fatalf("rep = %+v, %v", rep, err)
	}
	if got := strings.Join(found["go"], " "); got != "m/n z" {
		t.Fatalf("found %q", got)
	}
	found, rep, err = Walk(context.Background(), tree(names...), []string{"go"}, Options{})
	if err != nil || rep.DirsCut || len(found["go"]) != 52 || found["go"][0] != "a/runs/00/x" || found["go"][51] != "z" {
		t.Fatalf("found %q, %+v, %v", found["go"], rep, err)
	}
	kept, cut := Shallowest(found["go"], 3, func(d string) string { return d })
	if got := strings.Join(kept, " "); !cut || got != "z m/n a/runs/00/x" {
		t.Fatalf("kept %q, cut %v", got, cut)
	}
}

func TestOnlyTheTopOfANest(t *testing.T) {
	names := []string{"b/Cargo.toml", "b/x/y/Cargo.toml", "a/x/Cargo.toml", "a/x/y/Cargo.toml", "a-b/Cargo.toml", "b/testdata/z/go.mod"}
	found, _, err := Walk(context.Background(), tree(names...), []string{"go", "rust"}, Options{})
	if err != nil || strings.Join(found["rust"], " ") != "a/x a-b b" || len(found["go"]) != 0 {
		t.Fatalf("found %q, %v", found, err)
	}
}

func TestWhereAWalkWasCut(t *testing.T) {
	fsys := tree("a/b/c/f", "d/f", "e/g/f")
	for _, tt := range []struct {
		opts Options
		want []string
	}{
		{Options{}, nil},
		{Options{MaxDepth: 1}, []string{"a", "e"}},
		{Options{MaxDirs: 4}, []string{"e", "a/b"}},
		{Options{MaxDirs: 1}, []string{""}},
	} {
		_, rep, err := Files(context.Background(), fsys, "f", tt.opts)
		if err != nil || !slices.Equal(rep.Cut, tt.want) || rep.DirsCut != (tt.want != nil) {
			t.Errorf("%+v: cut %q, %+v, %v", tt.opts, rep.Cut, rep, err)
		}
	}
}
