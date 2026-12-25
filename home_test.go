package agentecosystem

import (
	"testing"

	"github.com/ChristopherDavenport/agentworkspace/ecosystem"
)

// TestHomeAgreesWithExpandHome holds this package's reading of {home}
// (leadingHome, checkHome) to ecosystem.ExpandHome's: they are refused alike,
// and what ExpandHome replaces is what leadingHome says leads.
func TestHomeAgreesWithExpandHome(t *testing.T) {
	for _, v := range []string{
		"", "/var/cache/x", "{homes}", "{homes}/x",
		"{home}", "{home}/go",
		"{home}x", "a{home}/x", "/x/{home}", "{home}/{home}", "{home}{home}",
	} {
		out, err := ecosystem.ExpandHome(v, "/h")
		if got := checkHome("v", v); (got == nil) != (err == nil) {
			t.Errorf("%q: checkHome = %v, ExpandHome = %v", v, got, err)
		}
		if err == nil && leadingHome(v) != (out != v) {
			t.Errorf("%q: leadingHome = %v, ExpandHome gave %q", v, leadingHome(v), out)
		}
	}
}
