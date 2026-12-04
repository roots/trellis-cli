package app

import (
	"os"
	"path/filepath"
	"runtime"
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

// LogDir is where long commands keep their logs: $TRELLIS_CONFIG_DIR/logs
// when that's set, else ~/Library/Logs/trellis on macOS and
// $XDG_STATE_HOME/trellis/logs (~/.local/state/trellis/logs) elsewhere.
func LogDir() string {
	if d := os.Getenv("TRELLIS_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "logs")
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Logs", "trellis")
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "trellis", "logs")
	}
	return filepath.Join(home, ".local", "state", "trellis", "logs")
}
