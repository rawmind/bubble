package cli

import (
	"os"
	"testing"

	"bubble/internal/config"
	"bubble/internal/preset"
)

func TestMain(m *testing.M) {
	warnLegacyMount = func(name string, cfg config.Config) {}
	dir, err := os.MkdirTemp("", "bubble-presets-")
	if err != nil {
		panic(err)
	}
	preset.UserPresetDir = func() string { return dir }
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
