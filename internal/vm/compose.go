package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

var composePrecedence = []string{"compose.yaml", "compose.yml", "docker-compose.yml"}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func resolveComposeFile(cwd, explicit string) (string, error) {
	if explicit != "" {
		p := explicit
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			return "", fmt.Errorf("bubble: error: compose file %q not found", explicit)
		}
		return p, nil
	}

	for _, name := range composePrecedence {
		if p := filepath.Join(cwd, name); fileExists(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("bubble: error: no compose file found (looked for compose.yaml, compose.yml, docker-compose.yml) — run bubble compose up from a project with one, or pass -f")
}

func ResolveComposeFile(cwd, explicit string) (string, error) {
	return resolveComposeFile(cwd, explicit)
}

func countStarted(out []byte) int {
	count := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "Creating") || strings.Contains(line, "Started") || strings.Contains(line, "Running") {
			count++
		}
	}
	return count
}

func ComposeUp(vmName string, cfg config.Config, projectDir, vmRelComposeFile string, noSync bool) error {
	if err := ensureShellImage(vmName, cfg); err != nil {
		return err
	}

	if !noSync {
		if err := SyncWorkspace(vmName, cfg, projectDir); err != nil {
			return err
		}
	}

	netName := networkNameFor(cfg.Name)
	if err := EnsureNetwork(vmName, cfg, netName); err != nil {
		return err
	}

	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	vmWorkspace := guestHome + "/" + workspaceRelPathFor(vmName, cfg)
	vmFile := vmWorkspace + "/" + vmRelComposeFile
	proj := composeProjectNameFor(cfg.Name)

	out, cerr := runShellExec(vmName, "sudo", "nerdctl", "compose",
		"-p", proj, "-f", vmFile, "--project-directory", vmWorkspace, "up", "-d")
	if lf, lerr := openTruncLog(cfg.ComposeLogPath()); lerr == nil {
		_, _ = lf.Write(out)
		_ = lf.Close()
	}
	if cerr != nil {
		return subprocess.WrapExitError(fmt.Sprintf("Failed to bring compose stack up (see %s)", cfg.ComposeLogPath()), out, cerr)
	}

	fmt.Fprintf(os.Stdout, "→ network %s ready\n", netName)
	fmt.Fprintf(os.Stdout, "✓ started %d services (see %s)\n", countStarted(out), cfg.ComposeLogPath())
	return nil
}
