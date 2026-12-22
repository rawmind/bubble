package vm

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"

	"bubble/internal/config"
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
				return err
			}
			continue
		}
		noteMovedRepoCommit(workspaceNoticeWriter, repo, states[repo.Name])
	}
	return nil
}

func mainRepoRenamed(cfg config.Config) (bool, error) {
	stored, has, err := config.ReadRepos(cfg)
	if err != nil {
		return false, err
	}
	return has && stored.Main != cfg.MainRepo, nil
}

func reposNeedWorkspaceAlone(vmName string, cfg config.Config) (bool, error) {
	renamed, err := mainRepoRenamed(cfg)
	if err != nil || renamed {
		return renamed, err
	}
	return addedReposNeedCopy(vmName, cfg)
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
	"bubble: error: refusing to copy a repo into the sandbox while a bubble session for this directory is live, because that session would not see it — exit that session first, then re-run",
	"bubble: error: refusing to copy a repo into the sandbox while this project's compose stack is running — run `bubble compose down` first, then re-run",
	"bubble: error: refusing to copy a repo into the sandbox while an export for this project is in flight — let the export finish, then re-run",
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

func joinSessionWithRepos(vmName string, cfg config.Config) (*sessionLock, error) {
	alone, err := reposNeedWorkspaceAlone(vmName, cfg)
	if err != nil {
		return nil, err
	}
	if !alone {
		session, err := joinSession(cfg, workspaceNoticeWriter)
		if err != nil {
			return nil, err
		}
		alone, err = reposNeedWorkspaceAlone(vmName, cfg)
		if err != nil {
			session.release()
			return nil, err
		}
		if !alone {
			if err := ensureAddedRepos(vmName, cfg, false); err != nil {
				session.release()
				return nil, err
			}
			return session, nil
		}
		session.release()
	}
	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return nil, errors.New(repoBusyRefusal)
	}
	if err != nil {
		return nil, err
	}
	if err := prepareReposExclusive(vmName, cfg); err != nil {
		session.release()
		return nil, err
	}
	if err := session.share(); err != nil {
		session.release()
		if errors.Is(err, errWorkspaceInUse) {
			return nil, errors.New(repoBusyRefusal)
		}
		return nil, err
	}
	return session, nil
}

func refuseMissingAddedRepos(vmName string, cfg config.Config) error {
	states, err := probeAddedRepos(vmName, cfg)
	if err != nil {
		return err
	}
	for _, repo := range cfg.AddedRepos {
		if addedRepoNeedsCopy(repo, states[repo.Name]) {
			return fmt.Errorf("bubble: error: repo %s is not fully copied into the sandbox yet — run `bubble shell`, or `bubble run` without --no-sync, to copy it in, then re-run", repo.Name)
		}
	}
	return nil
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
	fmt.Fprintf(workspaceNoticeWriter, "bubble: copying repo %s into the sandbox (read-only)...\n", repo.Name)
	hostHEAD, headErr := hostGitHEAD(repo.Path)
	if err := syncDir(vmName, cfg, repo.Path, dest); err != nil {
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
	if out, err := runShellExec(vmName, "sudo", "sh", "-c", script); err != nil {
		return subprocess.WrapExitError("Failed to remove the copy of repo "+name, out, err)
	}
	return nil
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
		args = append(args, "-v", dest+":"+workspaceMountPoint(cfg, repo.Name)+":ro")
	}
	return args, nil
}

const repoBusyRefusal = "bubble: error: a repo has to be copied into this directory's sandbox workspace, or the project's name in it changed (--as), which needs the workspace to itself, but another bubble session, run, reset or compose start is using it — wait for it to finish or exit it first, then re-run"

func RemoveRepo(vmName string, cfg config.Config, name string, vmExists bool) error {
	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return errors.New("bubble: error: refusing to remove a repo while another bubble session, run, reset or compose start is using this directory's sandbox workspace — wait for it to finish or exit it first, then re-run")
	}
	if err != nil {
		return err
	}
	defer session.release()

	var kept []config.Repo
	found := false
	for _, repo := range cfg.AddedRepos {
		if repo.Name == name {
			found = true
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

func ResetRepo(vmName string, cfg config.Config, name string) error {
	session, err := acquireExclusiveSession(cfg)
	if errors.Is(err, errWorkspaceInUse) {
		return errors.New(resetBusyRefusal)
	}
	if err != nil {
		return err
	}
	defer session.release()
	for _, repo := range cfg.AddedRepos {
		if repo.Name != name {
			continue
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
