package cli

import (
	"os/user"
	"strings"
	"testing"
)

// Under sudo the person is the one who ran sudo, not the service account the command runs as.
func TestLocalOperatorNamesThePersonBehindSudo(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip("no current user")
	}
	t.Setenv("SUDO_USER", "")
	if got := localOperator(); got != u.Username+" (local)" {
		t.Errorf("without sudo: %q", got)
	}
	t.Setenv("SUDO_USER", "neil")
	got := localOperator()
	if !strings.HasPrefix(got, "neil ") || !strings.Contains(got, "["+u.Username+"]") || !strings.HasSuffix(got, "(local)") {
		t.Errorf("under sudo: %q", got)
	}
}
