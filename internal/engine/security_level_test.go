package engine

import (
	"strings"
	"testing"

	"github.com/gopaytech/pergent.sh/internal/chain"
	"github.com/gopaytech/pergent.sh/internal/security"
)

// The engine passes chain.LoadScan's level to security.NoModelMessage, which
// matches on plain strings. This pins the 2 sides together.
func TestScanLevelMessages(t *testing.T) {
	t.Parallel()
	cases := []struct{ level, want string }{
		{chain.ScanLevelRepo, "security scan models of this repository"},
		{chain.ScanLevelTeam, "security scan models of team x"},
		{chain.ScanLevelGlobal, "security scan models of the admin settings"},
		{chain.ScanLevelReview, "in the review models"},
	}
	for _, c := range cases {
		if got := security.NoModelMessage(c.level, "x"); !strings.Contains(got, c.want) {
			t.Errorf("NoModelMessage(%q, x) = %q, want it to contain %q", c.level, got, c.want)
		}
	}
}
