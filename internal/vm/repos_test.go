package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func runLocallyInsteadOfVM(t *testing.T, guestHome string) {
	t.Helper()
	origOutput, origProbe := runShellOutput, probeVM
	t.Cleanup(func() { runShellOutput, probeVM = origOutput, origProbe })
	runShellOutput = func(name string, args ...string) ([]byte, []byte, error) {
		if len(args) == 3 && args[2] == "echo $HOME" {
			return []byte(guestHome + "\n"), nil, nil
		}
		t.Fatalf("unexpected VM command %q", args)
		return nil, nil, nil
	}
	probeVM = func(name string, args ...string) ([]byte, error) {
		require.Equal(t, "sudo", args[0])
		return exec.Command(args[1], args[2:]...).Output()
	}
}

func TestProbeAddedReposReadsEachRepoState(t *testing.T) {
	home := t.TempDir()
	runLocallyInsteadOfVM(t, home)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", AddedRepos: []config.Repo{
		{Name: "done", Path: "/src/done"},
		{Name: "libs/c", Path: "/src/it's c"},
		{Name: "half", Path: "/src/half"},
		{Name: "never", Path: "/src/never"},
		{Name: "done.commit", Path: "/src/other"},
	}}
	markers := filepath.Join(home, workspaceSentinelDirName, cfg.Name+addedReposSuffix)
	write := func(rel, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(markers, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(markers, rel), []byte(content), 0o644))
	}
	write("done/source", "/src/done\n")
	write("done/commit", strings.Repeat("a", 40)+"\n")
	write("libs/c/source", "/src/it's c\n")
	write("half/copying", "")

	states, err := probeAddedRepos("bubble-x", cfg)
	require.NoError(t, err)
	require.Equal(t, addedRepoState{copied: true, source: "/src/done", commit: strings.Repeat("a", 40)}, states["done"])
	require.Equal(t, addedRepoState{copied: true, source: "/src/it's c"}, states["libs/c"])
	require.Equal(t, addedRepoState{copying: true}, states["half"])
	require.Equal(t, addedRepoState{}, states["never"])
	require.Equal(t, addedRepoState{}, states["done.commit"], "a repo named like another repo's marker must have its own state")

	require.False(t, addedRepoNeedsCopy(cfg.AddedRepos[0], states["done"]))
	require.True(t, addedRepoNeedsCopy(config.Repo{Name: "done", Path: "/src/elsewhere"}, states["done"]), "a repo stored under the same name from another folder must be copied again")
	require.True(t, addedRepoNeedsCopy(cfg.AddedRepos[2], states["half"]))
	require.True(t, addedRepoNeedsCopy(cfg.AddedRepos[3], states["never"]))
}

func TestAddedRepoMountsAreReadOnlyAndOutsideTheWorkspace(t *testing.T) {
	home := t.TempDir()
	runLocallyInsteadOfVM(t, home)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", AddedRepos: []config.Repo{
		{Name: "lib", Path: "/src/lib"},
		{Name: "libs/c", Path: "/src/c"},
	}}
	args, err := addedRepoMounts("bubble-app-0000000000000000", cfg)
	require.NoError(t, err)
	require.Equal(t, []string{
		"-v", home + "/workspace.repos/lib:/home/wanderer/bubble/lib:ro",
		"-v", home + "/workspace.repos/libs/c:/home/wanderer/bubble/libs/c:ro",
	}, args)

	shared, err := addedRepoMounts(SharedVMName, cfg)
	require.NoError(t, err)
	require.Contains(t, shared, home+"/workspace/"+cfg.Name+".repos/lib:/home/wanderer/bubble/lib:ro")

	cfg.AddedRepos = append(cfg.AddedRepos, config.Repo{Name: "../escape", Path: "/x"})
	_, err = addedRepoMounts("bubble-app-0000000000000000", cfg)
	require.Error(t, err)
}

func TestContainerArgsMountTheMainRepoAtItsName(t *testing.T) {
	home := t.TempDir()
	runLocallyInsteadOfVM(t, home)
	cfg := buildContainerRunArgsTestConfig(t, "bubble-x", "wanderer")
	cfg.MainRepo = "app"
	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib"}}
	args := mustRunArgs(t, "bubble-x", "/home/vmuser/workspace", cfg, nil, "")
	require.Contains(t, args, "/home/vmuser/workspace:/home/wanderer/bubble/app")
	require.Contains(t, args, home+"/workspace.repos/lib:/home/wanderer/bubble/lib:ro")
	i := indexOf(args, "-w")
	require.Equal(t, "/home/wanderer/bubble/app", args[i+1])

	cfg.MainRepo = ""
	_, err := buildContainerRunArgs("bubble-x", "/home/vmuser/workspace", cfg, nil, "", "c")
	require.Error(t, err, "a container must never start without a main repo name, or the workspace would land on ~/bubble itself")
}

func TestCopyAddedRepoCreatesItsFoldersAsTheVMUserFirst(t *testing.T) {
	home := t.TempDir()
	runLocallyInsteadOfVM(t, home)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", SandboxDir: t.TempDir()}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	repo := config.Repo{Name: "lib", Path: t.TempDir()}

	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	var calls [][]string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		return nil, errors.New("stop")
	}

	require.Error(t, copyAddedRepo(SharedVMName, cfg, repo))
	require.Equal(t, [][]string{{"mkdir", "-p", home + "/workspace/" + cfg.Name + ".repos"}}, calls,
		"in the shared VM, ~/workspace is created by the first copy; a sudo mkdir there would leave it owned by root and every project's own copy would fail")
}

func runCopyStepsLocally(t *testing.T) {
	t.Helper()
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if args[0] == "sudo" {
			args = args[1:]
		}
		return exec.Command(args[0], args[1:]...).CombinedOutput()
	}
	t.Setenv("HOME", t.TempDir())
}

func TestCopyAddedRepoStartsOverALeftoverMarkerFolder(t *testing.T) {
	home := t.TempDir()
	runLocallyInsteadOfVM(t, home)
	runCopyStepsLocally(t)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", SandboxDir: t.TempDir()}
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("1001:1001\n"), 0o644))
	markers := filepath.Join(home, workspaceSentinelDirName, cfg.Name+addedReposSuffix)
	require.NoError(t, os.MkdirAll(filepath.Join(markers, "libs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(markers, "libs", "source"), []byte("/old\n"), 0o644))

	err := copyAddedRepo("bubble-app-0000000000000000", cfg, config.Repo{Name: "libs", Path: t.TempDir()})
	require.ErrorContains(t, err, "ssh config", "the copy must get as far as the rsync step")
	require.FileExists(t, filepath.Join(markers, "libs", "copying"))
	require.NoFileExists(t, filepath.Join(markers, "libs", "source"), "an unfinished copy must not look finished")
	require.DirExists(t, filepath.Join(home, "workspace.repos", "libs"))
}

func TestRenamingTheMainRepoNeedsTheWorkspaceAlone(t *testing.T) {
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app"}))
	reason, _, err := repoWorkNeeded("bubble-x", cfg)
	require.NoError(t, err)
	require.Empty(t, reason)

	cfg.MainRepo = "renamed"
	reason, _, err = repoWorkNeeded("bubble-x", cfg)
	require.NoError(t, err)
	require.Contains(t, reason, "rename")
}

func TestRefreshReposKeepsWhatAnotherCommandStoredMeanwhile(t *testing.T) {
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app"}))
	stale := cfg

	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: "/src/lib"}}}))

	got, err := refreshRepos(stale)
	require.NoError(t, err)
	require.Equal(t, []config.Repo{{Name: "lib", Path: "/src/lib"}}, got.AddedRepos, "a start that read the list before another command added a repo must not drop it")

	stale.RepoAdds = []config.RepoAdd{{Repo: config.Repo{Name: "other", Path: "/src/other"}}}
	stale.RepoAs = "main"
	got, err = refreshRepos(stale)
	require.NoError(t, err)
	require.Equal(t, "main", got.MainRepo)
	require.Equal(t, []config.Repo{{Name: "lib", Path: "/src/lib"}, {Name: "other", Path: "/src/other"}}, got.AddedRepos)

	stale.RepoAdds = []config.RepoAdd{{Repo: config.Repo{Name: "LIB", Path: "/src/elsewhere"}}}
	_, err = refreshRepos(stale)
	require.ErrorContains(t, err, "changed while this command was starting")

	stale.RepoAdds = []config.RepoAdd{{Repo: config.Repo{Name: "again", Path: "/src/lib"}}}
	_, err = refreshRepos(stale)
	require.ErrorContains(t, err, "was added as repo lib by another bubble command")

	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app"}))
	removed := cfg
	removed.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib"}}
	got, err = refreshRepos(removed)
	require.NoError(t, err)
	require.Empty(t, got.AddedRepos, "a repo removed meanwhile must stay removed")

	removed.RepoAdds = []config.RepoAdd{{Repo: config.Repo{Name: "lib", Path: "/src/lib"}}}
	got, err = refreshRepos(removed)
	require.NoError(t, err)
	require.Equal(t, []config.Repo{{Name: "lib", Path: "/src/lib"}}, got.AddedRepos, "a repo this command asked for is added again, not dropped without a word")
}

func stubRepoProbe(t *testing.T, state func() addedRepoState) {
	t.Helper()
	origProbe := probeAddedRepos
	t.Cleanup(func() { probeAddedRepos = origProbe })
	probeAddedRepos = func(_ string, cfg config.Config) (map[string]addedRepoState, error) {
		states := map[string]addedRepoState{}
		for _, repo := range cfg.AddedRepos {
			states[repo.Name] = state()
		}
		return states, nil
	}
}

func TestJoiningASessionNeverCopiesARepoUnderTheSharedLock(t *testing.T) {
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib"}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{lib}}))
	cfg.AddedRepos = []config.Repo{lib}
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copying: true} })

	origWindow := exclusiveRetryWindow
	t.Cleanup(func() { exclusiveRetryWindow = origWindow })
	exclusiveRetryWindow = 50 * time.Millisecond

	other, err := openSessionLock(cfg)
	require.NoError(t, err)
	defer other.release()
	require.NoError(t, other.share())

	session, _, err := joinSessionWithRepos("bubble-x", cfg)
	require.Nil(t, session)
	require.ErrorContains(t, err, "to itself to finish copying repo lib", "an unfinished copy must wait for the workspace to be free, not run next to a live session")
}

func TestJoiningASessionWaitsForACopyInProgress(t *testing.T) {
	origPoll := workspaceLockPoll
	t.Cleanup(func() { workspaceLockPoll = origPoll })
	workspaceLockPoll = 10 * time.Millisecond

	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib"}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{lib}}))
	cfg.AddedRepos = []config.Repo{lib}
	var copied atomic.Bool
	stubRepoProbe(t, func() addedRepoState {
		if copied.Load() {
			return addedRepoState{copied: true, source: "/src/lib"}
		}
		return addedRepoState{copying: true}
	})

	copier, err := acquireExclusiveSession(cfg)
	require.NoError(t, err)
	go func() {
		time.Sleep(200 * time.Millisecond)
		copied.Store(true)
		copier.release()
	}()

	session, got, err := joinSessionWithRepos("bubble-x", cfg)
	require.NoError(t, err, "a plain start must wait for another command's copy, not be refused")
	defer session.release()
	require.Equal(t, []config.Repo{lib}, got.AddedRepos)
}

func TestTwoStartsAtOnceBothGetThroughAPendingCopy(t *testing.T) {
	origPoll, origWindow := workspaceLockPoll, exclusiveRetryWindow
	t.Cleanup(func() { workspaceLockPoll, exclusiveRetryWindow = origPoll, origWindow })
	workspaceLockPoll = 5 * time.Millisecond

	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib"}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{lib}}))
	cfg.AddedRepos = []config.Repo{lib}
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copying: true} })

	other, err := openSessionLock(cfg)
	require.NoError(t, err)
	require.NoError(t, other.share())
	go func() {
		time.Sleep(100 * time.Millisecond)
		other.release()
	}()

	_, err = acquireExclusiveWithin(cfg, time.Second)
	require.NoError(t, err, "a start that briefly holds the shared lock to look at the VM must not make another start give up")
}
