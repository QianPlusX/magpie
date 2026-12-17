package smartroute

import (
	"path/filepath"
	"testing"
)

// Mode defaults to classic and round-trips through routing-mode.json;
// anything other than smart is stored as classic.
func TestModePersists(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "cfg"))
	if got := Mode(); got != ModeClassic {
		t.Fatalf("default mode = %q, want classic", got)
	}
	if got := SetMode(ModeSmart); got != ModeSmart || Mode() != ModeSmart {
		t.Fatalf("SetMode(smart) = %q, Mode() = %q", got, Mode())
	}
	if got := SetMode("bogus"); got != ModeClassic || Mode() != ModeClassic {
		t.Fatalf("SetMode(bogus) = %q, Mode() = %q", got, Mode())
	}
}
