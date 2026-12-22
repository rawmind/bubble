package vm

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"

	"bubble/internal/config"
	"bubble/internal/readout"
	"bubble/internal/subprocess"
)

const addedReposSuffix = ".repos"

const addedRepoTokenPrefix = "bubble-repo:"

const (
	repoMarkerSource  = "/source"
	repoMarkerCopying = "/copying"
	repoMarkerCommit  = "/commit"
)

type addedRepoState struct {
	copied  bool
	copying bool
	source  string
	commit  string
}

func addedReposRootFor(guestHome, vmName string, cfg config.Config) string {
	return guestHome + "/" + workspaceRelPathFor(vmName, cfg) + addedReposSuffix
}

func addedRepoMarkerRootFor(guestHome string, cfg config.Config) string {
	return guestHome + "/" + workspaceSentinelDirName + "/" + cfg.Name + addedReposSuffix
}

func addedRepoPaths(guestHome, vmName string, cfg config.Config, name string) (dest, marker string) {
	return addedReposRootFor(guestHome, vmName, cfg) + "/" + name, addedRepoMarkerRootFor(guestHome, cfg) + "/" + name
}

func workspaceMountPoint(cfg config.Config, name string) string {
	return "/home/" + cfg.ContainerdUser + "/bubble/" + name
}

func mainRepoName(cfg config.Config) (string, error) {
	if err := config.ValidRepoName(cfg.MainRepo); err != nil {
		return "", fmt.Errorf("bubble: error: no valid name for this project's repo in the sandbox: %w", err)
	}
	return cfg.MainRepo, nil
}

var probeAddedRepos = func(vmName string, cfg config.Config) (map[string]addedRepoState, error) {
	states := map[string]addedRepoState{}
	if len(cfg.AddedRepos) == 0 {
		return states, nil
	}
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return nil, err
	}
	var script strings.Builder
	for _, repo := range cfg.AddedRepos {
		_, marker := addedRepoPaths(guestHome, vmName, cfg, repo.Name)
		n := shellSingleQuote(repo.Name)
		src, copying, commit := shellSingleQuote(marker+repoMarkerSource), shellSingleQuote(marker+repoMarkerCopying), shellSingleQuote(marker+repoMarkerCommit)
		fmt.Fprintf(&script, "if [ -f %s ]; then c=$(head -c 64 %s 2>/dev/null | tr -d ' \\n'); printf '%s %%s done %%s %%s\\n' %s \"${c:--}\" \"$(head -c 4096 %s | tr -d '\\n')\"; elif [ -e %s ]; then printf '%s %%s copying\\n' %s; else printf '%s %%s absent\\n' %s; fi\n",
			src, commit, addedRepoTokenPrefix, n, src, copying, addedRepoTokenPrefix, n, addedRepoTokenPrefix, n)
	}
	out, err := answerFromVM(vmName, "sudo", "sh", "-c", script.String())
	if err != nil {
		return nil, subprocess.WrapExitError("Failed to check the added repos in the sandbox", out, err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), " ", 5)
		if len(fields) < 3 || fields[0] != addedRepoTokenPrefix {
			continue
		}
		state := addedRepoState{}
		switch fields[2] {
		case "done":
			if len(fields) < 5 {
				continue
			}
			state.copied, state.source = true, fields[4]
			if fields[3] != "-" {
				state.commit = fields[3]
			}
		case "copying":
			state.copying = true
		}
		states[fields[1]] = state
	}
	return states, nil
}

func addedRepoNeedsCopy(repo config.Repo, state addedRepoState) bool {
	return !state.copied || state.source != repo.Path
}

func sameRepos(stored config.Repos, cfg config.Config) bool {
	added := cfg.AddedRepos
	if added == nil {
		added = []config.Repo{}
	}
	have := stored.Added
	if have == nil {
		have = []config.Repo{}
	}
	return stored.Main == cfg.MainRepo && reflect.DeepEqual(have, added)
}

func storeRepoList(cfg config.Config) error {
	stored, has, err := config.ReadRepos(cfg)
	if err != nil {
		return err
	}
	if has && sameRepos(stored, cfg) {
		return nil
	}
	return config.WriteRepos(cfg, config.Repos{Main: cfg.MainRepo, Added: cfg.AddedRepos})
}

func refreshRepos(cfg config.Config) (config.Config, error) {
	if cfg.MainRepo == "" {
		return cfg, nil
	}
	stored, has, err := config.ReadRepos(cfg)
	if err != nil || !has {
		return cfg, err
	}
	main := stored.Main
	if cfg.RepoAs != "" {
		main = cfg.RepoAs
	}
	added := append([]config.Repo{}, stored.Added...)
	for _, repo := range cfg.RepoAdds {
		present := false
		for i, have := range added {
			if have.Path != repo.Path {
				continue
			}
			if have.Name != repo.Name {
				return cfg, fmt.Errorf("bubble: error: %s was added as repo %s by another bubble command while this one was starting — check `bubble repo ls` and re-run", repo.Path, have.Name)
			}
			if repo.SetMode {
				added[i].Writable = repo.Writable
			}
			present = true
		}
		if !present {
			added = append(added, repo.Repo)
		}
	}
	merged := config.Repos{Main: main, Added: added}
	if err := merged.Validate(); err != nil {
		return cfg, fmt.Errorf("bubble: error: the repo list of this workspace changed while this command was starting, and the repos it adds no longer fit: %v — check `bubble repo ls` and re-run", err)
	}
	cfg.MainRepo, cfg.AddedRepos = main, added
	return cfg, nil
}

func storedRepo(stored config.Repos, repo config.Repo) bool {
	_, ok := storedEntry(stored, repo)
	return ok
}

func storedEntry(stored config.Repos, repo config.Repo) (config.Repo, bool) {
	for _, have := range stored.Added {
		if have.Name == repo.Name && have.Path == repo.Path {
			return have, true
		}
	}
	return config.Repo{}, false
}

func repoModeChanges(stored config.Repos, cfg config.Config) []config.Repo {
	var changes []config.Repo
	for _, repo := range cfg.AddedRepos {
		if have, ok := storedEntry(stored, repo); ok && have.Writable != repo.Writable {
			changes = append(changes, repo)
		}
	}
	return changes
}

func modeChangeReason(repo config.Repo) string {
	return "make repo " + repo.Name + " " + repo.Mode()
}

func checkRepoModeChanges(vmName string, cfg config.Config, recopy bool) error {
	stored, _, err := config.ReadRepos(cfg)
	if err != nil {
		return err
	}
	changes := repoModeChanges(stored, cfg)
	if len(changes) == 0 {
		return nil
	}
	if err := guardRepoChange(vmName, cfg); err != nil {
		return err
	}
	for _, repo := range changes {
		if repo.Writable {
			continue
		}
		if !recopy {
			return fmt.Errorf("bubble: error: making repo %s read-only copies it in again from the host, and --no-sync never copies anything in — run the same command without --no-sync", repo.Name)
		}
		if err := refuseUnexportedRepoChanges(vmName, cfg, repo, fmt.Sprintf("bubble: error: refusing to make repo %s read-only, because its copy in the sandbox has changes that are not on the host", repo.Name), fmt.Sprintf("to keep them, apply them on the host with `bubble export --repo %s --apply` and re-run; to drop them, run `bubble reset --repo %s`, which copies the repo in again from the host, and re-run", repo.Name, repo.Name)); err != nil {
			return err
		}
		if err := removeAddedRepoCopy(vmName, cfg, repo.Name); err != nil {
			return err
		}
	}
	return nil
}

var refuseUnexportedRepoChanges = func(vmName string, cfg config.Config, repo config.Repo, refusal, remedy string) error {
	only := cfg
	only.AddedRepos = []config.Repo{repo}
	states, err := probeAddedRepos(vmName, only)
	if err != nil {
		return err
	}
	if addedRepoNeedsCopy(repo, states[repo.Name]) {
		return nil
	}
	hostHEAD, err := hostGitHEAD(repo.Path)
	if err != nil {
		return fmt.Errorf("%s: could not read the host commit of %s to compare: %v — %s", refusal, readout.Inline(repo.Path), err, remedy)
	}
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	dest, _ := addedRepoPaths(guestHome, vmName, cfg, repo.Name)
	hidden, err := recordedHiddenPaths(cfg, repo.Name, repo.Path)
	if err != nil {
		return fmt.Errorf("%s: could not check it for changes (%s) — %s", refusal, readout.Inline(lastLine(err.Error())), remedy)
	}
	var patch, out []byte
	err = withWorkspaceLock(cfg, func() error {
		var runErr error
		patch, out, runErr = runExportContainer(vmName, hidden, buildExportContainerArgs(dest, workspaceMountPoint(cfg, repo.Name), hostHEAD, cfg.ContainerdUser, cfg.Name, imageTagFor(vmName, cfg), false, false)...)
		return runErr
	})
	if err != nil {
		if strings.Contains(string(out), headMismatchMarker) {
			return fmt.Errorf("%s: its history no longer contains the host commit %.12s — %s", refusal, hostHEAD, remedy)
		}
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("%s: could not check it for changes (%s) — %s", refusal, readout.Inline(lastLine(detail)), remedy)
	}
	if len(patch) == 0 {
		return nil
	}
	if refuseCopiesAndRenames(patch) == nil {
		if _, err := runHostGitApply(repo.Path, patch, "--reverse", "--check"); err == nil {
			return nil
		}
	}
	stat, _ := parseExportSummary(string(readout.Console(out)))
	summary := strings.TrimSpace(stat)
	if summary == "" {
		summary = "untracked files"
	}
	return fmt.Errorf("%s (%s) — %s", refusal, readout.Inline(lastLine(summary)), remedy)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

func repoWorkNeeded(vmName string, cfg config.Config) (string, map[string]addedRepoState, error) {
	stored, has, err := config.ReadRepos(cfg)
	if err != nil {
		return "", nil, err
	}
	states, err := probeAddedRepos(vmName, cfg)
	if err != nil {
		return "", nil, err
	}
	if has && stored.Main != cfg.MainRepo {
		return "rename this project's folder in the sandbox to " + cfg.MainRepo, states, nil
	}
	for _, repo := range cfg.AddedRepos {
		have, ok := storedEntry(stored, repo)
		if !ok {
			return "add repo " + repo.Name, states, nil
		}
		if have.Writable != repo.Writable {
			return modeChangeReason(repo), states, nil
		}
	}
	for _, repo := range cfg.AddedRepos {
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return "finish copying repo " + repo.Name, states, nil
		}
	}
	return "", states, nil
}

func ensureAddedRepos(vmName string, cfg config.Config, recopyAll bool) error {
	states, err := probeAddedRepos(vmName, cfg)
	if err != nil {
		return err
	}
	if err := storeRepoList(cfg); err != nil {
		return err
	}
	for _, repo := range cfg.AddedRepos {
		if recopyAll || addedRepoNeedsCopy(repo, states[repo.Name]) {
			if err := copyAddedRepo(vmName, cfg, repo); err != nil {
				return fmt.Errorf("%w\nbubble: repo %s was not copied in; it is tried again at the next start. To stop adding it, run `bubble repo rm %s`", err, repo.Name, repo.Name)
			}
			continue
		}
		noteMovedRepoCommit(workspaceNoticeWriter, repo, states[repo.Name])
	}
	return nil
}

func addedReposNeedCopy(vmName string, cfg config.Config) (bool, error) {
	states, err := probeAddedRepos(vmName, cfg)
	if err != nil {
		return false, err
	}
	for _, repo := range cfg.AddedRepos {
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return true, nil
		}
	}
	return false, nil
}

var repoChangeRefusals = []string{
	"bubble: error: refusing to add a repo to the sandbox or change its mode while a bubble session for this directory is live, because that session would not see the change — exit that session first, then re-run",
	"bubble: error: refusing to add a repo to the sandbox or change its mode while this project's compose stack is running — run `bubble compose down` first, then re-run",
	"bubble: error: refusing to add a repo to the sandbox or change its mode while an export for this project is in flight — let the export finish, then re-run",
}

func guardRepoChange(vmName string, cfg config.Config) error {
	for i, predicate := range livenessPredicates {
		live, err := predicate.live(vmName, cfg)
		if err != nil {
			return err
		}
		if live {
			if i == 0 {
				return errors.New(repoChangeRefusals[i] + leftoverSessionHint(vmName, cfg))
			}
			return errors.New(repoChangeRefusals[i])
		}
	}
	return nil
}

func prepareReposExclusive(vmName string, cfg config.Config) error {
	if err := checkRepoModeChanges(vmName, cfg, true); err != nil {
		return err
	}
	needCopy, err := addedReposNeedCopy(vmName, cfg)
	if err != nil {
		return err
	}
	if needCopy {
		if err := guardRepoChange(vmName, cfg); err != nil {
			return err
		}
	}
	return ensureAddedRepos(vmName, cfg, false)
}

func repoBusyRefusal(reason string) error {
	return fmt.Errorf("bubble: error: bubble needs this directory's sandbox workspace to itself to %s, but another bubble session, run, reset or compose start is using it — wait for it to finish or exit it first, then re-run", reason)
}

func noteMovedRepoCommits(cfg config.Config, states map[string]addedRepoState) {
	for _, repo := range cfg.AddedRepos {
		noteMovedRepoCommit(workspaceNoticeWriter, repo, states[repo.Name])
	}
}

func joinSessionWithRepos(vmName string, cfg config.Config) (*sessionLock, config.Config, error) {
	session, err := joinSession(cfg, workspaceNoticeWriter)
	if err != nil {
		return nil, cfg, err
	}
	cfg, err = refreshRepos(cfg)
	if err != nil {
		session.release()
		return nil, cfg, err
	}
	reason, states, err := repoWorkNeeded(vmName, cfg)
	if err != nil {
		session.release()
		return nil, cfg, err
	}
	if reason == "" {
		if err := storeFirstRepoList(cfg); err != nil {
			session.release()
			return nil, cfg, err
		}
		noteMovedRepoCommits(cfg, states)
		announceRepos(workspaceNoticeWriter, cfg)
		return session, cfg, nil
	}
	session.release()

	session, err = acquireExclusiveWithin(cfg, exclusiveRetryWindow)
	if errors.Is(err, errWorkspaceInUse) {
		return nil, cfg, repoBusyRefusal(reason)
	}
	if err != nil {
		return nil, cfg, err
	}
	cfg, err = refreshRepos(cfg)
	if err == nil {
		err = prepareReposExclusive(vmName, cfg)
	}
	if err != nil {
		session.release()
		return nil, cfg, err
	}
	if err := session.share(); err != nil {
		session.release()
		if errors.Is(err, errWorkspaceInUse) {
			return nil, cfg, errors.New("bubble: error: the repos are ready, but another bubble command took this directory's sandbox workspace before this session could start — re-run to start the session")
		}
		return nil, cfg, err
	}
	announceRepos(workspaceNoticeWriter, cfg)
	return session, cfg, nil
}

func storeFirstRepoList(cfg config.Config) error {
	if cfg.MainRepo == "" || len(cfg.AddedRepos) > 0 {
		return nil
	}
	_, has, err := config.ReadRepos(cfg)
	if err != nil || has {
		return err
	}
	return config.WriteRepos(cfg, config.Repos{Main: cfg.MainRepo})
}

func refuseMissingAddedRepos(vmName string, cfg config.Config) error {
	stored, _, err := config.ReadRepos(cfg)
	if err != nil {
		return err
	}
	states, err := probeAddedRepos(vmName, cfg)
	if err != nil {
		return err
	}
	for _, repo := range cfg.AddedRepos {
		if !storedRepo(stored, repo) {
			return fmt.Errorf("bubble: error: repo %s is not in this workspace yet, and --no-sync never copies anything in — run the same command without --no-sync to add it", repo.Name)
		}
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return fmt.Errorf("bubble: error: repo %s is not fully copied into the sandbox yet — run `bubble shell`, or `bubble run` without --no-sync, to copy it in, then re-run", repo.Name)
		}
	}
	return nil
}

func announceRepos(w io.Writer, cfg config.Config) {
	if len(cfg.AddedRepos) == 0 {
		return
	}
	parts := []string{cfg.MainRepo + " (main, writable)"}
	for _, repo := range cfg.AddedRepos {
		parts = append(parts, fmt.Sprintf("%s (%s, from %s)", repo.Name, repo.Mode(), readout.Inline(repo.Path)))
	}
	fmt.Fprintf(w, "bubble: repos in this workspace (under ~/bubble): %s\n", strings.Join(parts, ", "))
}

func noteMovedRepoCommit(w io.Writer, repo config.Repo, state addedRepoState) {
	if state.commit == "" || !hostHEADPattern.MatchString(state.commit) {
		return
	}
	hostHEAD, err := hostGitHEAD(repo.Path)
	if err != nil || hostHEAD == state.commit {
		return
	}
	fmt.Fprintf(w, "bubble: note: repo %s was copied from host commit %.12s, but it is now at %.12s on the host. To copy it again, run `bubble reset --repo %s`.\n", repo.Name, state.commit, hostHEAD, repo.Name)
}

func copyAddedRepo(vmName string, cfg config.Config, repo config.Repo) error {
	return withWorkspaceLock(cfg, func() error {
		return copyAddedRepoLocked(vmName, cfg, repo)
	})
}

func copyAddedRepoLocked(vmName string, cfg config.Config, repo config.Repo) error {
	if _, err := readBubbleIgnore(repo.Path); err != nil {
		return err
	}
	if _, _, err := readRunUserIDs(cfg); err != nil {
		return err
	}
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	dest, marker := addedRepoPaths(guestHome, vmName, cfg, repo.Name)
	if out, err := runShellExec(vmName, "mkdir", "-p", addedReposRootFor(guestHome, vmName, cfg)); err != nil {
		return subprocess.WrapExitError("Failed to prepare the copy of repo "+repo.Name, out, err)
	}
	start := "rm -rf -- " + shellSingleQuote(marker) +
		" && mkdir -p " + shellSingleQuote(marker) + " " + shellSingleQuote(dest) +
		" && touch " + shellSingleQuote(marker+repoMarkerCopying)
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", start); err != nil {
		return subprocess.WrapExitError("Failed to prepare the copy of repo "+repo.Name, out, err)
	}
	fmt.Fprintf(workspaceNoticeWriter, "bubble: copying repo %s into the sandbox (%s)...\n", repo.Name, repo.Mode())
	hostHEAD, headErr := hostGitHEAD(repo.Path)
	if err := syncDir(vmName, cfg, repo.Path, dest, repo.Name); err != nil {
		return err
	}
	finish := "printf '%s\\n' " + shellSingleQuote(repo.Path) + " > " + shellSingleQuote(marker+repoMarkerSource) +
		" && rm -f " + shellSingleQuote(marker+repoMarkerCopying)
	if headErr == nil {
		finish = "echo " + shellSingleQuote(hostHEAD) + " > " + shellSingleQuote(marker+repoMarkerCommit) + " && " + finish
	}
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", finish); err != nil {
		return subprocess.WrapExitError("Failed to record the copy of repo "+repo.Name, out, err)
	}
	return nil
}

func removeAddedRepoCopy(vmName string, cfg config.Config, name string) error {
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return err
	}
	dest, marker := addedRepoPaths(guestHome, vmName, cfg, name)
	script := "rm -rf -- " + shellSingleQuote(dest) + " " + shellSingleQuote(marker)
	return withWorkspaceLock(cfg, func() error {
		if out, err := runShellExec(vmName, "sudo", "sh", "-c", script); err != nil {
			return subprocess.WrapExitError("Failed to remove the copy of repo "+name, out, err)
		}
		if err := os.Remove(hiddenListPath(cfg, name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("bubble: error: could not remove the list of files .bubbleignore kept out of repo %s: %w", name, err)
		}
		return nil
	})
}

func addedRepoMounts(vmName string, cfg config.Config) ([]string, error) {
	if len(cfg.AddedRepos) == 0 {
		return nil, nil
	}
	guestHome, err := resolveGuestHome(vmName)
	if err != nil {
		return nil, err
	}
	var args []string
	for _, repo := range cfg.AddedRepos {
		if err := config.ValidRepoName(repo.Name); err != nil {
			return nil, fmt.Errorf("bubble: error: %w", err)
		}
		dest, _ := addedRepoPaths(guestHome, vmName, cfg, repo.Name)
		mount := dest + ":" + workspaceMountPoint(cfg, repo.Name)
		if !repo.Writable {
			mount += ":ro"
		}
		args = append(args, "-v", mount)
	}
	return args, nil
}

func RemoveRepo(vmName string, cfg config.Config, name string, vmExists, force bool) error {
	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return errors.New("bubble: error: refusing to remove a repo while another bubble session, run, reset or compose start is using this directory's sandbox workspace — wait for it to finish or exit it first, then re-run")
	}
	if err != nil {
		return err
	}
	defer session.release()
	cfg, err = refreshRepos(cfg)
	if err != nil {
		return err
	}

	var kept []config.Repo
	var removed config.Repo
	found := false
	for _, repo := range cfg.AddedRepos {
		if repo.Name == name {
			found, removed = true, repo
			continue
		}
		kept = append(kept, repo)
	}
	if !found {
		if name == cfg.MainRepo {
			return fmt.Errorf("bubble: error: %s is this project's own repo and cannot be removed", name)
		}
		return fmt.Errorf("bubble: error: no repo named %q in this workspace — `bubble repo ls` lists them", name)
	}
	if vmExists {
		live, err := liveSessionForProject(vmName, cfg)
		if err != nil {
			return err
		}
		if live {
			return errors.New("bubble: error: refusing to remove a repo while a bubble session for this directory is live, because it has the repo mounted — exit that session first, then re-run" + leftoverSessionHint(vmName, cfg))
		}
		if removed.Writable && !force {
			if err := ensureShellImage(vmName, cfg); err != nil {
				return err
			}
			if err := refuseUnexportedRepoChanges(vmName, cfg, removed, fmt.Sprintf("bubble: error: refusing to remove repo %s, because its copy in the sandbox has changes that are not on the host", name), fmt.Sprintf("to keep them, apply them on the host with `bubble export --repo %s --apply` and re-run; to drop them, run `bubble repo rm --force %s`", name, name)); err != nil {
				return err
			}
		}
		if err := removeAddedRepoCopy(vmName, cfg, name); err != nil {
			return err
		}
	}
	cfg.AddedRepos = kept
	if err := config.WriteRepos(cfg, config.Repos{Main: cfg.MainRepo, Added: kept}); err != nil {
		return err
	}
	slog.Debug("removed repo", "name", name)
	return nil
}

func ResetRepo(vmName string, cfg config.Config, name string, confirmed bool) error {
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
	for _, repo := range cfg.AddedRepos {
		if repo.Name != name {
			continue
		}
		if repo.Writable && !confirmed {
			return ErrResetNeedsConfirmation
		}
		live, err := liveSessionForProject(vmName, cfg)
		if err != nil {
			return err
		}
		if live {
			return errors.New(resetSessionRefusal + leftoverSessionHint(vmName, cfg))
		}
		if err := copyAddedRepo(vmName, cfg, repo); err != nil {
			return err
		}
		return storeRepoList(cfg)
	}
	return fmt.Errorf("bubble: error: no added repo named %q in this workspace — `bubble repo ls` lists them", name)
}
