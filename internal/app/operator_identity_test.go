package app

import (
	"strings"
	"testing"

	"github.com/OpenTollGate/tollgate-installer/internal/i18n"
)

func TestOperatorIdentityCopyExplainsSharedPseudonym(t *testing.T) {
	page := string(indexHTML)
	for _, want := range []string{
		"Every TollGate operator is a c08r4d0r",
		"shared pseudonym",
		"cobrador",
		"Spanish and Portuguese",
		"fee collector",
		"You’re a c08r4d0r",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("installer page missing %q", want)
		}
	}
	for _, stale := range []string{"Cobrador Island", "Welcome home, Cobrador.", "Every TollGate has a Cobrador."} {
		if strings.Contains(page, stale) {
			t.Errorf("installer page still contains stale copy %q", stale)
		}
	}
	for _, key := range []string{"cobrador.intro", "cobrador.infoLabel", "cobrador.infoBody", "cobrador.success"} {
		if strings.TrimSpace(i18n.T("en", key)) == "" {
			t.Errorf("English catalogue has no value for %s", key)
		}
	}
}
