package vm

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"bubble/internal/config"
	"bubble/internal/network"
	"bubble/internal/readout"
)

const resetBusyRefusal = "bubble: error: refusing to reset the sandbox workspace while another bubble session, run, reset or compose start is using it or just starting — wait for it to finish or exit it first, then re-run"

var plainContainerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// The hint is a command for the user to paste, so a container name that is
// not plain is left out rather than quoted into it.
func leftoverSessionHint(vmName string, cfg config.Config) string {
	out, err := answerFromVM(vmName, "sudo", "nerdctl", "ps", "--filter", "label=bubble.session="+cfg.Name, "--format", "{{.Names}}")
	if err != nil {
		return ""
	}
	var names []string
	for _, name := range strings.Fields(string(out)) {
		if !plainContainerName.MatchString(name) {
			return ""
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf(". Its container: %s. If no bubble session or run for this directory is still open, it was left by one that did not end cleanly; remove it with `limactl shell %s -- sudo nerdctl rm -f %s`", strings.Join(names, ", "), vmName, strings.Join(names, " "))
}

var ErrResetNeedsConfirmation = errors.New("bubble: error: resetting the sandbox workspace requires confirmation")

func guardAgainstLiveResetClobber(vmName string, cfg config.Config) error {
	for _, predicate := range livenessPredicates {
		live, err := predicate.live(vmName, cfg)
		if err != nil {
			return err
		}
		if live {
			if predicate.refusal == resetSessionRefusal {
				return errors.New(predicate.refusal + leftoverSessionHint(vmName, cfg))
			}
			return errors.New(predicate.refusal)
		}
	}
	return nil
}

var removeWatch = func(vmName string, cfg config.Config) error {
	return network.RemoveWatch(Guest(vmName), cfg)
}

func ResetWorkspace(vmName string, cfg config.Config, projectDir string, confirmed bool) error {
	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return errors.New(resetBusyRefusal)
	}
	if err != nil {
		return err
	}
	defer session.release()

	cfg, err = refreshRepos(cfg)
	if err != nil {
		return err
	}

	if err := guardAgainstLiveResetClobber(vmName, cfg); err != nil {
		return err
	}

	if !confirmed {
		return ErrResetNeedsConfirmation
	}

	err = withWorkspaceLock(cfg, func(lock workspaceLock) error {
		if err := guardAgainstLiveResetClobber(vmName, cfg); err != nil {
			return err
		}
		if err := network.RemoveLimit(Guest(vmName), cfg); err != nil {
			return err
		}
		if err := removeWatch(vmName, cfg); err != nil {
			fmt.Fprintf(warnSink, "bubble: warning: the program that logs connections was not removed; the reset goes on: %s\n", readout.Inline(strings.TrimPrefix(err.Error(), "bubble: error: ")))
		}
		return populateWorkspace(lock, vmName, cfg, projectDir)
	})
	if err != nil || cfg.MainRepo == "" {
		return err
	}
	return ensureAddedRepos(vmName, cfg, true)
}
