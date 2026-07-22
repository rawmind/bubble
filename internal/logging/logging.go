package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type teeWriter struct {
	mu     sync.Mutex
	stderr io.Writer
	file   io.Writer
	mute   bool
}

func (t *teeWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file != nil {
		_, _ = t.file.Write(p)
	}
	if !t.mute && t.stderr != nil {
		_, _ = t.stderr.Write(p)
	}
	return len(p), nil
}

var (
	tee = &teeWriter{stderr: os.Stderr}
	lvl slog.LevelVar
	fh  *os.File
)

func parseLevel(raw string) (slog.Level, string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return slog.LevelWarn, ""
	}
	var l slog.Level
	if err := (&l).UnmarshalText([]byte(trimmed)); err != nil {
		return slog.LevelWarn, fmt.Sprintf("bubble: unknown BUBBLE_LOG_LEVEL %q, using warn", raw)
	}
	return l, ""
}

func Init() {
	level, warn := parseLevel(os.Getenv("BUBBLE_LOG_LEVEL"))
	lvl.Set(level)
	if warn != "" {
		fmt.Fprintln(os.Stderr, warn)
	}
	handler := slog.NewTextHandler(tee, &slog.HandlerOptions{Level: &lvl})
	slog.SetDefault(slog.New(handler))
}

func AttachFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	tee.mu.Lock()
	prev := fh
	tee.file = f
	fh = f
	tee.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return nil
}

func Close() error {
	tee.mu.Lock()
	f := fh
	fh = nil
	tee.file = nil
	tee.mu.Unlock()
	if f != nil {
		return f.Close()
	}
	return nil
}

func MuteStderr() {
	tee.mu.Lock()
	tee.mute = true
	tee.mu.Unlock()
}

func UnmuteStderr() {
	tee.mu.Lock()
	tee.mute = false
	tee.mu.Unlock()
}
