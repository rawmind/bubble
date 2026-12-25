package vm

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestWritableRepoMountsWithoutReadOnly(t *testing.T) {
	home := t.TempDir()
	runLocallyInsteadOfVM(t, home)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", AddedRepos: []config.Repo{
		{Name: "lib", Path: "/src/lib", Writable: true},
		{Name: "c", Path: "/src/c"},
	}}
	args, err := addedRepoMounts("bubble-app-0000000000000000", cfg)
	require.NoError(t, err)
	require.Equal(t, []string{
		"-v", home + "/workspace.repos/lib:/home/wanderer/bubble/lib",
		"-v", home + "/workspace.repos/c:/home/wanderer/bubble/c:ro",
	}, args)
}

func TestRefreshReposAppliesOnlyARequestedModeChange(t *testing.T) {
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib", Writable: true}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{lib}}))

	plain := cfg
	plain.RepoAdds = []config.RepoAdd{{Repo: config.Repo{Name: "lib", Path: "/src/lib"}}}
	got, err := refreshRepos(plain)
	require.NoError(t, err)
	require.Equal(t, []config.Repo{lib}, got.AddedRepos, "a plain --with must keep the stored mode, even if this command read the list before it changed")

	readOnly := cfg
	readOnly.RepoAdds = []config.RepoAdd{{Repo: config.Repo{Name: "lib", Path: "/src/lib"}, SetMode: true}}
	got, err = refreshRepos(readOnly)
	require.NoError(t, err)
	require.Equal(t, []config.Repo{{Name: "lib", Path: "/src/lib"}}, got.AddedRepos)

	reason, _, err := repoWorkNeededWithoutProbe(t, got)
	require.NoError(t, err)
	require.Equal(t, "make repo lib read-only", reason)
}

func repoWorkNeededWithoutProbe(t *testing.T, cfg config.Config) (string, map[string]addedRepoState, error) {
	t.Helper()
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copied: true, source: "/src/lib"} })
	return repoWorkNeeded("bubble-x", cfg)
}

func stubNothingLive(t *testing.T) {
	t.Helper()
	stubResetLiveSessions(t, nil)
	stubResetProjectContainers(t, nil, nil)
	routeShellOutputToShellExec(t)
	stubResetExportProbe(t, "", "", nil)
}

func stubUnexportedCheck(t *testing.T, result error) *[]string {
	t.Helper()
	orig := refuseUnexportedRepoChanges
	t.Cleanup(func() { refuseUnexportedRepoChanges = orig })
	var checked []string
	refuseUnexportedRepoChanges = func(_ string, _ config.Config, repo config.Repo, refusal, remedy string) error {
		checked = append(checked, repo.Name)
		if result != nil {
			return fmt.Errorf("%s — %s", refusal, remedy)
		}
		return nil
	}
	return &checked
}

func TestModeChangesCheckForUnexportedWorkOnlyWhenGoingReadOnly(t *testing.T) {
	stubNothingLive(t)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{
		{Name: "lib", Path: "/src/lib", Writable: true},
		{Name: "c", Path: "/src/c"},
	}}))

	checked := stubUnexportedCheck(t, errors.New("dirty"))
	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib", Writable: true}, {Name: "c", Path: "/src/c", Writable: true}}
	require.NoError(t, checkRepoModeChanges("bubble-x", cfg, true), "making a repo writable keeps its copy and needs no check")
	require.Empty(t, *checked)

	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib"}, {Name: "c", Path: "/src/c"}}
	err := checkRepoModeChanges("bubble-x", cfg, true)
	require.ErrorContains(t, err, "refusing to make repo lib read-only")
	require.ErrorContains(t, err, "bubble export --repo lib")
	require.Equal(t, []string{"lib"}, *checked)
}

func TestGoingReadOnlyCopiesTheRepoInAgain(t *testing.T) {
	home := t.TempDir()
	stubNothingLive(t)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: "/src/lib", Writable: true}}}))
	checked := stubUnexportedCheck(t, nil)
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	var removed []string
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		switch {
		case len(args) == 3 && args[2] == "echo $HOME":
			return []byte(home + "\n"), nil
		case len(args) == 4 && args[0] == "sudo" && strings.HasPrefix(args[3], "rm -rf -- "):
			removed = append(removed, args[3])
		}
		return nil, nil
	}
	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib"}}

	err := checkRepoModeChanges("bubble-x", cfg, false)
	require.ErrorContains(t, err, "--no-sync never copies anything in")
	require.Empty(t, *checked)
	require.Empty(t, removed)

	require.NoError(t, checkRepoModeChanges("bubble-x", cfg, true))
	require.Equal(t, []string{"lib"}, *checked)
	require.Len(t, removed, 1, "the old copy and its marker go, so the next step copies the repo in fresh from the host")
	require.Contains(t, removed[0], ".repos/lib' ")
}

func TestModeChangeRefusedWhileASessionIsLive(t *testing.T) {
	stubResetLiveSessions(t, []string{"bubble-app-0000000000000000"})
	stubResetProjectContainers(t, nil, nil)
	checked := stubUnexportedCheck(t, nil)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: "/src/lib"}}}))
	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib", Writable: true}}
	err := checkRepoModeChanges("bubble-x", cfg, true)
	require.ErrorContains(t, err, "change its mode while a bubble session for this directory is live")
	require.Empty(t, *checked)
}

func TestResetOfAWritableRepoNeedsConfirmation(t *testing.T) {
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: "/src/lib", Writable: true}}}))
	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib", Writable: true}}
	err := ResetRepo("bubble-x", cfg, "lib", false)
	require.ErrorIs(t, err, ErrResetNeedsConfirmation)
}

func TestRemovingAWritableRepoChecksForUnexportedWork(t *testing.T) {
	home := t.TempDir()
	stubNothingLive(t)
	origExec := runShellExec
	t.Cleanup(func() { runShellExec = origExec })
	var removed []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[1] == "nerdctl" && args[2] == "image":
			return nil, nil
		case len(args) == 3 && args[2] == "echo $HOME":
			return []byte(home + "\n"), nil
		case len(args) == 4 && args[0] == "sudo" && args[1] == "sh" && strings.HasPrefix(args[3], "rm -rf -- "):
			removed = append(removed, args[3])
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected VM command %q", args)
	}
	routeShellOutputToShellExec(t)

	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib", Writable: true}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{lib}}))
	cfg.AddedRepos = []config.Repo{lib}

	checked := stubUnexportedCheck(t, errors.New("dirty"))
	err := RemoveRepo("bubble-x", cfg, "lib", true, false)
	require.ErrorContains(t, err, "refusing to remove repo lib")
	require.ErrorContains(t, err, "bubble repo rm --force lib")
	require.Equal(t, []string{"lib"}, *checked)
	require.Empty(t, removed)
	stored, _, err := config.ReadRepos(cfg)
	require.NoError(t, err)
	require.Equal(t, []config.Repo{lib}, stored.Added)

	require.NoError(t, RemoveRepo("bubble-x", cfg, "lib", true, true))
	require.Equal(t, []string{"lib"}, *checked, "--force must not look for changes")
	require.Len(t, removed, 1)
	stored, _, err = config.ReadRepos(cfg)
	require.NoError(t, err)
	require.Empty(t, stored.Added)
}
