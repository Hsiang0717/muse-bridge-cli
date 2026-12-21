package session

import (
	"path/filepath"
	"testing"
	"time"

	cfg "muse/internal/config"
)

func withTempConfig(t *testing.T, dir string) {
	t.Helper()
	museHome := t.TempDir()
	t.Setenv("MUSE_HOME", museHome)
	prevPath := cfg.SetConfigPathOverride(filepath.Join(museHome, "muse-config.json"))
	restore := cfg.SwapStateForTest(&cfg.Config{NodeID: "test", Current: dir}, time.Time{})
	t.Cleanup(func() {
		restore()
		cfg.SetConfigPathOverride(prevPath)
	})
}
