package vm

import (
	"log/slog"
	"os"
)
var logLvl = os.Getenv("BUBBLE_LOG_LEVEL");

var logger *slog.Logger
func init() {
	defaultSlogLevel := slog.LevelWarn
	switch logLvl {
	case "debug":
		defaultSlogLevel = slog.LevelDebug
	case "info":
		defaultSlogLevel = slog.LevelInfo
	case "warn":
		defaultSlogLevel = slog.LevelWarn
	case "error":
		defaultSlogLevel = slog.LevelError
	}
	logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: defaultSlogLevel}).WithGroup("internal/vm"))
}