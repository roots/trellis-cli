package app

import (
	"os"
	"path/filepath"
)

// ConfigDir is where Trellis keeps your own settings and keys:
// $TRELLIS_CONFIG_DIR, else $XDG_CONFIG_HOME/trellis, else
// ~/.config/trellis (as trellis-cli 1.x).
func ConfigDir() string {
	if d := os.Getenv("TRELLIS_CONFIG_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "trellis")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "trellis")
}
