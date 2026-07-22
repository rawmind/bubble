package vm

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

//go:embed dockerfile/Dockerfile
var bubbleAgentDockerfile []byte

const imageMarkerVersion = "v2-run-user"

func resolveDockerfileBytes(cfg config.Config) ([]byte, error) {
	if cfg.DockerfilePath == "" {
		return bubbleAgentDockerfile, nil
	}
	b, err := os.ReadFile(cfg.DockerfilePath)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: could not read custom Dockerfile %q: %w", cfg.DockerfilePath, err)
	}
	return b, nil
}

func extractBaseImageRef(dockerfile []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(dockerfile))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "FROM") {
			return fields[1]
		}
	}
	return ""
}

func imageSourceHash(resolvedBytes []byte, runUser, fromRef string) string {
	h := sha256.New()
	h.Write([]byte(imageMarkerVersion))
	h.Write(resolvedBytes)
	h.Write([]byte("RUN_USER=" + runUser))
	h.Write([]byte(fromRef))
	return hex.EncodeToString(h.Sum(nil))
}

func buildImage(name string, cfg config.Config) error {
	resolved, err := resolveDockerfileBytes(cfg)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "bubble-agent-dockerfile-*")
	if err != nil {
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(resolved); err != nil {
		tmp.Close()
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}

	if out, err := runShellExec(name, "sh", "-lc", "sudo mkdir -p /tmp/bubble-agent && sudo chown $(id -u):$(id -g) /tmp/bubble-agent"); err != nil {
		return subprocess.WrapExitError("Failed to prepare build context in VM", out, err)
	}

	if out, err := runCopy(tmp.Name(), name+":/tmp/bubble-agent/Dockerfile"); err != nil {
		return subprocess.WrapExitError("Failed to copy Dockerfile into VM", out, err)
	}

	if out, err := runShellExec(name, "sudo", "nerdctl", "build", "-t", "bubble-agent", "--build-arg", "RUN_USER="+cfg.ContainerdUser, "/tmp/bubble-agent"); err != nil {
		return subprocess.WrapExitError("Failed to build bubble-agent image", out, err)
	}

	uidOut, err := runShellExec(name, "sudo", "nerdctl", "run", "--rm", "bubble-agent", "id", "-u", cfg.ContainerdUser)
	if err != nil {
		return subprocess.WrapExitError("Failed to discover sandbox user UID", uidOut, err)
	}
	gidOut, err := runShellExec(name, "sudo", "nerdctl", "run", "--rm", "bubble-agent", "id", "-g", cfg.ContainerdUser)
	if err != nil {
		return subprocess.WrapExitError("Failed to discover sandbox user GID", gidOut, err)
	}

	uid := strings.TrimSpace(string(uidOut))
	gid := strings.TrimSpace(string(gidOut))
	if err := os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not write sandbox user UID/GID cache: %w", err)
	}
	if err := os.WriteFile(cfg.RunUserIDsCachePath(), []byte(uid+":"+gid+"\n"), 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write sandbox user UID/GID cache: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}
	hash := imageSourceHash(resolved, cfg.ContainerdUser, extractBaseImageRef(resolved))
	if err := os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(hash+"\n"+time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}

	return nil
}

func imageMarkerIsCurrent(cfg config.Config) (bool, error) {
	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	resolved, err := resolveDockerfileBytes(cfg)
	if err != nil {
		return false, err
	}

	expected := imageSourceHash(resolved, cfg.ContainerdUser, extractBaseImageRef(resolved))
	stored := strings.SplitN(string(data), "\n", 2)[0]
	return stored == expected, nil
}

func readRunUserIDs(cfg config.Config) (uid, gid string, err error) {
	data, err := os.ReadFile(cfg.RunUserIDsCachePath())
	if err != nil {
		return "", "", fmt.Errorf("bubble: error: could not read cached sandbox user UID/GID: %w", err)
	}

	trimmed := strings.TrimSpace(string(data))
	parts := strings.Split(trimmed, ":")
	if len(parts) != 2 || !isDigitsOnly(parts[0]) || !isDigitsOnly(parts[1]) {
		return "", "", fmt.Errorf("bubble: error: malformed cached sandbox user UID/GID %q", trimmed)
	}

	return parts[0], parts[1], nil
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
