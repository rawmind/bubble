package vm

import (
	_ "embed"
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

// imageMarkerVersion is written as the first line of the image-built
// marker file. It exists to distinguish this phase's Dockerfile (wanderer
// user, sudo, relocated /root paths) from any pre-phase image/marker, so
// an upgrade never silently trusts a stale image missing the wanderer
// user — see imageMarkerIsCurrent (Pitfall 3).
const imageMarkerVersion = "v2-run-user"

// buildImage builds the bubble-agent container image inside the named
// Lima VM from the embedded, unmodified copy of ai-sandbox/Dockerfile
// (D-08), writing a host-side marker file strictly after the build
// succeeds (VM-04). Every subprocess failure is wrapped via
// subprocess.WrapExitError and leaves no marker file behind.
func buildImage(name string, cfg config.Config) error {
	tmp, err := os.CreateTemp("", "bubble-agent-dockerfile-*")
	if err != nil {
		return fmt.Errorf("bubble: error: could not stage Dockerfile: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(bubbleAgentDockerfile); err != nil {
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
	if err := os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\n"+time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return fmt.Errorf("bubble: error: could not write image-built marker: %w", err)
	}

	return nil
}

// imageMarkerIsCurrent reports whether the host-side image-built marker
// exists and was written by a build that carries this phase's
// imageMarkerVersion (Pitfall 3). A missing marker is the ordinary
// "not built yet" case and returns (false, nil), never an error. A marker
// whose first line doesn't match imageMarkerVersion — including a
// pre-phase marker in the old bare-timestamp format — is correctly
// reported as stale, also (false, nil). Any other read error (e.g. a
// directory where a file is expected) is propagated unwrapped so the
// caller can add its own context.
func imageMarkerIsCurrent(cfg config.Config) (bool, error) {
	data, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	firstLine := strings.SplitN(string(data), "\n", 2)[0]
	return firstLine == imageMarkerVersion, nil
}

// readRunUserIDs reads back the cached numeric UID/GID pair buildImage
// discovers and writes to cfg.RunUserIDsCachePath() (D-02). Every failure
// mode — a missing file, an unreadable file, or malformed content — returns
// a non-nil, "bubble: error:"-prefixed error; it never panics or returns an
// empty-string silent success.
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

// isDigitsOnly reports whether s is a non-empty string of ASCII digits —
// the shape a real `id -u`/`id -g` UID/GID value always has. Used by
// readRunUserIDs to reject malformed cache content (extra colons,
// non-numeric text) instead of silently accepting it (T-04.1-02).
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
