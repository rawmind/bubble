package vm

import (
	"strings"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

const syncRefusalPrefix = "bubble: error: refusing to copy the host project in, because that would overwrite "
const catchUpRefusalPrefix = "bubble: error: no completed copy is recorded for this sandbox's workspace (it was created by an older bubble, or the last copy was interrupted), and copying the host project in again would overwrite "

var listLiveSessions = ListLiveSessions
var listProjectContainers = ListBubbleContainers
var livenessPredicates = []struct {
	live          func(vmName string, cfg config.Config) (bool, error)
	catchUpRemedy string
}{
	{
		live:          liveSessionForProject,
		catchUpRemedy: "the workspace a live bubble session for this directory is using — run `bubble export` on the host first if it holds work worth keeping, then exit that session and re-run",
	},
	{
		live:          composeStackRunningFor,
		catchUpRemedy: "the bind-mount sources this project's running compose services hold open, which corrupts data directories and databases mid-write — run `bubble compose down` first, then re-run",
	},
	{
		live:          liveExportForProject,
		catchUpRemedy: "the tree an in-flight `bubble export` for this project is computing its patch against — let the export finish, then re-run",
	},
}

func liveSessionForProject(vmName string, cfg config.Config) (bool, error) {
	sessions, err := listLiveSessions(vmName)
	if err != nil {
		return false, err
	}
	for _, label := range sessions {
		if label == cfg.Name {
			return true, nil
		}
	}
	return false, nil
}

func composeStackRunningFor(vmName string, cfg config.Config) (bool, error) {
	rows, err := listProjectContainers(vmName)
	if err != nil {
		return false, err
	}
	project := composeProjectNameFor(cfg.Name)
	for _, row := range rows {
		if row.Project == project {
			return true, nil
		}
	}
	return false, nil
}

func liveExportForProject(vmName string, cfg config.Config) (bool, error) {
	stdout, stderr, err := runShellOutput(vmName, "sudo", "nerdctl", "ps", "--filter", "label="+exportLabelKey+"="+cfg.Name, "--format", "{{.ID}}")
	if err != nil {
		return false, subprocess.WrapExitError("Failed to list running exports", stderr, err)
	}
	for _, line := range strings.Split(string(stdout), "\n") {
		if strings.TrimSpace(line) != "" {
			return true, nil
		}
	}
	return false, nil
}
