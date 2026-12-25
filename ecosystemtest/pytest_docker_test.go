//go:build docker

package ecosystemtest_test

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	workspace "github.com/ChristopherDavenport/agentworkspace"

	"github.com/ChristopherDavenport/agentecosystem/checks"
	"github.com/ChristopherDavenport/agentecosystem/ecosystemtest"
	"github.com/ChristopherDavenport/agentecosystem/reader"
)

// pytestSpec is the table's case for the check checks.Discover derives for a uv
// project: what a made place runs, its setup and then its run, is the build. So
// it holds with a warm cache, fails with a cold one, holds after a fetch, and
// package reader reads the report from what the place printed.
func pytestSpec(t *testing.T) ecoSpec {
	t.Helper()
	ds, rep, err := checks.Discover(context.Background(), os.DirFS("testdata/pytest"), checks.Options{})
	if err != nil || len(ds) != 1 {
		t.Fatalf("the test project's checks: %v, %+v, %v", ds, rep, err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	line := func(c workspace.PlanCommand) string {
		words := []string{"env"}
		for _, k := range slices.Sorted(maps.Keys(c.Env)) {
			words = append(words, quote(k+"="+c.Env[k]))
		}
		for _, a := range c.Argv {
			words = append(words, quote(a))
		}
		return strings.Join(words, " ")
	}
	d := ds[0].Default
	return ecoSpec{
		name:         "uv",
		project:      "pytest",
		interpreters: true,
		build:        []string{"sh", "-c", line(d.Setup[0]) + " >&2 && " + line(d.Plan.Run[0])},
		built: func(t *testing.T, output string) {
			s, err := reader.Read(d.Reader, strings.NewReader(output), reader.Options{})
			if err != nil || s.Passed != 2 || s.Failed != 0 {
				t.Errorf("the report: %+v, %v, of\n%s", s, err, output)
			}
		},
	}
}

// recording is a place that keeps what each good run of build printed.
type recording struct {
	ecosystemtest.Place
	build []string
	built []string
}

func (r *recording) Run(ctx context.Context, c ecosystemtest.Command) (ecosystemtest.Outcome, error) {
	out, err := r.Place.Run(ctx, c)
	if err == nil && out.Exit == 0 && slices.Equal(c.Argv, r.build) {
		r.built = append(r.built, out.Output)
	}
	return out, err
}
