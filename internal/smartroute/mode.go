package smartroute

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/yetone/magpie/internal/appdir"
)

// Mode is the active routing rule set: the classic routing groups ("classic")
// or the independent smart routing rules ("smart"). The two rule sets never
// run at the same time.
const (
	ModeClassic = "classic"
	ModeSmart   = "smart"
)

type modeFile struct {
	Mode string `json:"mode"`
}

func modePath() string { return filepath.Join(appdir.Config(), "routing-mode.json") }

// Mode returns the active routing mode, defaulting to classic.
func Mode() string {
	data, err := os.ReadFile(modePath())
	if err == nil {
		var f modeFile
		if json.Unmarshal(data, &f) == nil && f.Mode == ModeSmart {
			return ModeSmart
		}
	}
	return ModeClassic
}

// SetMode persists the active routing mode and returns it.
func SetMode(mode string) string {
	if mode != ModeSmart {
		mode = ModeClassic
	}
	_ = os.MkdirAll(filepath.Dir(modePath()), 0o755)
	if b, err := json.Marshal(modeFile{Mode: mode}); err == nil {
		_ = os.WriteFile(modePath(), b, 0o644)
	}
	return mode
}
