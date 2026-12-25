package checks

import (
	"os"
	"slices"
	"testing"

	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// vitest 2 and 4 call the file of a killed worker passed, with every test
// pending, which the reader takes for skipped. Judge is what tells: the
// tests expected of the file have no skip of their own.
func TestJudgeKilledWorkerOfVitest(t *testing.T) {
	out, err := os.Open("../reader/testdata/jstest-vitest2-killed.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	s, err := reader.Read("js-test", out, reader.Options{Root: "/w"})
	if err != nil {
		t.Fatal(err)
	}
	// The reader alone names no failure.
	if s.Failed != 0 || s.Passed != 1 || s.Skipped != 3 {
		t.Fatalf("summary = %+v", s)
	}
	expect := []Expected{
		{Package: "test/good.test.js", Tests: []string{"good"}},
		{Package: "test/k.test.js", Tests: []string{"after", "first", "killed"}},
	}
	missing, failed, skipped := Judge(expect, s)
	want := []string{"test/k.test.js.after", "test/k.test.js.first", "test/k.test.js.killed"}
	if len(missing) != 0 || len(failed) != 0 || !slices.Equal(skipped, want) {
		t.Fatalf("missing %q, failed %q, skipped %q", missing, failed, skipped)
	}
}
