package cli

import (
	"os"
	"testing"

	"bubble/internal/config"
)

func TestMain(m *testing.M) {
	warnLegacyMount = func(name string, cfg config.Config) {}
	os.Exit(m.Run())
}
