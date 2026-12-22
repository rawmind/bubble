package vm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	require.NoError(t, checkRepoModeChanges("bubble-x", cfg), "making a repo writable keeps its copy and needs no check")
	require.Empty(t, *checked)

	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib"}, {Name: "c", Path: "/src/c"}}
	err := checkRepoModeChanges("bubble-x", cfg)
	require.ErrorContains(t, err, "refusing to make repo lib read-only")
	require.ErrorContains(t, err, "bubble export --repo lib")
	require.Equal(t, []string{"lib"}, *checked)
}

func TestModeChangeRefusedWhileASessionIsLive(t *testing.T) {
	stubResetLiveSessions(t, []string{"bubble-app-0000000000000000"})
	stubResetProjectContainers(t, nil, nil)
	checked := stubUnexportedCheck(t, nil)
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", SandboxDir: t.TempDir()}
	require.NoError(t, config.WriteRepos(cfg, config.Repos{Main: "app", Added: []config.Repo{{Name: "lib", Path: "/src/lib"}}}))
	cfg.AddedRepos = []config.Repo{{Name: "lib", Path: "/src/lib", Writable: true}}
	err := checkRepoModeChanges("bubble-x", cfg)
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

func stubUnexportedCheckVM(t *testing.T, home string, stat string, exportErr error) *[][]string {
	t.Helper()
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copied: true, source: "/src/lib"} })
	origRevParse, origOutput, origContainer := runHostGitRevParse, runShellOutput, runExportContainer
	t.Cleanup(func() {
		runHostGitRevParse, runShellOutput, runExportContainer = origRevParse, origOutput, origContainer
	})
	runHostGitRevParse = func(string) ([]byte, error) { return []byte(strings.Repeat("a", 40) + "\n"), nil }
	runShellOutput = func(string, ...string) ([]byte, []byte, error) { return []byte(home + "\n"), nil, nil }
	var calls [][]string
	runExportContainer = func(_ string, args ...string) ([]byte, []byte, error) {
		calls = append(calls, args)
		return nil, []byte(stat), exportErr
	}
	return &calls
}

func TestUnexportedCheckRunsADryRunExportOfThatRepoOnly(t *testing.T) {
	home := t.TempDir()
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib", Writable: true}

	calls := stubUnexportedCheckVM(t, home, untrackedMarker+"\n", nil)
	require.NoError(t, refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy"))
	require.Len(t, *calls, 1)
	args := strings.Join((*calls)[0], " ")
	require.Contains(t, args, "-v "+home+"/workspace.repos/lib:/home/wanderer/bubble/lib ")
	require.Contains(t, args, "DRY_RUN=1")
	require.NotContains(t, args, "/workspace:", "only the repo being checked may be mounted")

	stubUnexportedCheckVM(t, home, " 1 file changed, 1 insertion(+)\n"+untrackedMarker+"\n", nil)
	err := refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy")
	require.EqualError(t, err, "refused (1 file changed, 1 insertion(+)) — remedy")

	stubUnexportedCheckVM(t, home, untrackedMarker+"\nnew.txt\n", nil)
	err = refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy")
	require.ErrorContains(t, err, "untracked files")

	stubUnexportedCheckVM(t, home, headMismatchMarker+": container=x host=y\n", errors.New("exit status 17"))
	err = refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy")
	require.ErrorContains(t, err, "no longer contains the host commit")

	calls = stubUnexportedCheckVM(t, home, "", nil)
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copying: true} })
	require.NoError(t, refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy"), "an unfinished copy holds no work to lose")
	require.Empty(t, *calls)
}

func multiExportConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := exportTestConfig(t)
	cfg.MainRepo = "app"
	cfg.ContainerdUser = "wanderer"
	cfg.AddedRepos = []config.Repo{
		{Name: "lib", Path: "/src/lib", Writable: true},
		{Name: "libs/b", Path: "/src/b", Writable: true},
		{Name: "c", Path: "/src/c"},
	}
	return cfg
}

type multiExportStub struct {
	patches  map[string]string
	stats    map[string]string
	fail     map[string]error
	mounts   []string
	applied  []string
	checked  []string
	applyErr map[string]bool
}

func stubMultiExport(t *testing.T, s *multiExportStub) {
	t.Helper()
	routeShellOutputToShellExec(t)
	restoreExportChangesVars(t)
	stubUnfinishedCopy(t, false)
	origProbe := probeAddedRepos
	t.Cleanup(func() { probeAddedRepos = origProbe })
	probeAddedRepos = func(_ string, cfg config.Config) (map[string]addedRepoState, error) {
		states := map[string]addedRepoState{}
		for _, repo := range cfg.AddedRepos {
			states[repo.Name] = addedRepoState{copied: true, source: repo.Path}
		}
		return states, nil
	}
	lookupHostGit = func(string) (string, error) { return "/usr/bin/git", nil }
	runHostGitRevParse = func(string) ([]byte, error) { return []byte(strings.Repeat("d", 40) + "\n"), nil }
	ensureExistingVM = func(string, config.Config) error { return nil }
	runShellExec = func(name string, args ...string) ([]byte, error) {
		switch {
		case len(args) >= 3 && args[1] == "nerdctl" && args[2] == "image":
			return nil, nil
		case len(args) == 3 && args[2] == "echo $HOME":
			return []byte("/home/wanderer\n"), nil
		}
		return nil, fmt.Errorf("unexpected VM command %q", args)
	}
	runExportContainer = func(_ string, args ...string) ([]byte, []byte, error) {
		mount := ""
		for i, a := range args {
			if a == "-v" {
				mount = args[i+1]
			}
		}
		s.mounts = append(s.mounts, mount)
		name := mount[strings.LastIndex(mount, ":/home/wanderer/bubble/")+len(":/home/wanderer/bubble/"):]
		if err := s.fail[name]; err != nil {
			return nil, []byte(headMismatchMarker + ": container=x host=y\n"), err
		}
		return []byte(s.patches[name]), []byte(s.stats[name] + "\n" + untrackedMarker + "\n"), nil
	}
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "--check" {
			s.checked = append(s.checked, dir)
			if s.applyErr[dir] {
				return []byte("error: patch does not apply"), errors.New("exit status 1")
			}
			return nil, nil
		}
		if s.applyErr[dir] {
			return []byte("error: patch does not apply"), errors.New("exit status 1")
		}
		s.applied = append(s.applied, dir)
		return nil, nil
	}
}

func TestExportWritesOnePatchPerWritableRepo(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{
		patches: map[string]string{"app": "diff app\n", "lib": "diff lib\n"},
		stats:   map[string]string{"app": " 1 file changed", "lib": " 2 files changed"},
	}
	stubMultiExport(t, s)
	require.NoError(t, os.WriteFile(cfg.PatchFilePath(), []byte("old single patch"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.OutputDir(), "gone.patch"), []byte("old"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cfg.OutputDir(), "notes.txt"), []byte("keep"), 0o600))

	var buf strings.Builder
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{InfoWriter: &buf}))

	require.Equal(t, []string{
		"/home/wanderer/workspace:/home/wanderer/bubble/app",
		"/home/wanderer/workspace.repos/lib:/home/wanderer/bubble/lib",
		"/home/wanderer/workspace.repos/libs/b:/home/wanderer/bubble/libs/b",
	}, s.mounts, "each writable repo is exported in its own container, and a read-only one never")
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(cfg.OutputDir(), name))
		require.NoError(t, err, name)
		return string(data)
	}
	require.Equal(t, "diff app\n", read("app.patch"))
	require.Equal(t, "diff lib\n", read("lib.patch"))
	require.Equal(t, "", read("libs+b.patch"))
	require.Equal(t, "keep", read("notes.txt"))
	_, err := os.Stat(cfg.PatchFilePath())
	require.True(t, os.IsNotExist(err), "a patch from an earlier export must not be mistaken for this one")
	require.Equal(t, "old", read("gone.patch"), "a patch file bubble did not name must be left alone")
	out := buf.String()
	require.Contains(t, out, "app: 1 file changed (app.patch)")
	require.Contains(t, out, "lib: 2 files changed (lib.patch)")
	require.Contains(t, out, "libs/b: no changes (libs+b.patch)")
	require.Contains(t, out, "c: read-only, not exported")
}

func TestExportWritesNothingWhenOneRepoHasDiverged(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{
		patches: map[string]string{"app": "diff app\n"},
		fail:    map[string]error{"lib": errors.New("exit status 17")},
	}
	stubMultiExport(t, s)

	err := ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{InfoWriter: &strings.Builder{}})
	require.ErrorContains(t, err, "repo lib: its sandbox HEAD has diverged")
	require.ErrorContains(t, err, "bubble reset --repo lib")
	require.ErrorContains(t, err, "Nothing was written")
	entries, readErr := os.ReadDir(cfg.OutputDir())
	require.NoError(t, readErr)
	require.Empty(t, entries)
}

func TestExportOfSeveralReposNeedsRepoForOutputOrStdout(t *testing.T) {
	cfg := multiExportConfig(t)
	stubMultiExport(t, &multiExportStub{})
	for _, output := range []string{"-", filepath.Join(t.TempDir(), "x.patch")} {
		err := ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Output: output, InfoWriter: &strings.Builder{}})
		require.ErrorContains(t, err, "need --repo <name>")
		require.ErrorContains(t, err, "app, lib, libs/b")
	}
}

func TestExportOfOneRepo(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{patches: map[string]string{"libs/b": "diff b\n"}}
	stubMultiExport(t, s)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.OutputDir(), "app.patch"), []byte("app from before"), 0o600))

	target := filepath.Join(t.TempDir(), "b.patch")
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Repo: "libs/b", Output: target, InfoWriter: &strings.Builder{}}))
	require.Equal(t, []string{"/home/wanderer/workspace.repos/libs/b:/home/wanderer/bubble/libs/b"}, s.mounts)
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "diff b\n", string(data))
	data, err = os.ReadFile(filepath.Join(cfg.OutputDir(), "app.patch"))
	require.NoError(t, err)
	require.Equal(t, "app from before", string(data), "exporting one repo must leave the other repos' patches alone")

	require.NoError(t, os.WriteFile(cfg.RepoPatchFilePath("lib"), []byte("old lib"), 0o600))
	var buf strings.Builder
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Repo: "libs/b", InfoWriter: &buf}))
	require.Contains(t, buf.String(), "still holds patches from an earlier export: app.patch, lib.patch")

	err = ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Repo: "c"})
	require.ErrorContains(t, err, "repo c is read-only, so it is never exported")
	err = ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Repo: "nope"})
	require.ErrorContains(t, err, `no repo named "nope"`)
}

func TestExportApplyChecksEveryPatchBeforeChangingAnyRepo(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{
		patches:  map[string]string{"app": "diff app\n", "lib": "diff lib\n", "libs/b": "diff b\n"},
		applyErr: map[string]bool{"/src/b": true},
	}
	stubMultiExport(t, s)
	err := ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Apply: true, InfoWriter: &strings.Builder{}})
	require.ErrorContains(t, err, "no host repo was changed")
	require.ErrorContains(t, err, "repo libs/b: error: patch does not apply")
	require.Equal(t, []string{"/src/app", "/src/lib", "/src/b"}, s.checked)
	require.Empty(t, s.applied)

	s2 := &multiExportStub{patches: map[string]string{"app": "diff app\n", "lib": "diff lib\n"}}
	stubMultiExport(t, s2)
	var buf strings.Builder
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Apply: true, InfoWriter: &buf}))
	require.Equal(t, []string{"/src/app", "/src/lib"}, s2.applied, "an empty patch is not applied")
	require.Contains(t, buf.String(), "applied to the host working trees")
}

func TestExportApplyNamesWhatChangedWhenALaterStepFails(t *testing.T) {
	restoreExportChangesVars(t)
	calls := 0
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "--check" {
			return nil, nil
		}
		calls++
		if dir == "/src/lib" {
			return []byte("error: lib.go: already exists in working directory"), errors.New("exit status 1")
		}
		return nil, nil
	}
	err := applyPatchesToHost([]exportResult{
		{target: exportTarget{name: "app", hostDir: "/src/app"}, patch: []byte("a")},
		{target: exportTarget{name: "lib", hostDir: "/src/lib"}, patch: []byte("b")},
		{target: exportTarget{name: "c", hostDir: "/src/c"}, patch: []byte("c")},
	}, false)
	require.ErrorContains(t, err, "applying the patch of repo lib")
	require.ErrorContains(t, err, "failed, and it was not changed")
	require.ErrorContains(t, err, "changed on the host before it: app; not applied: c")
	require.Equal(t, 2, calls)
}

func TestExportApplyOfAnUnchangedRepoAppliesNothing(t *testing.T) {
	cfg := multiExportConfig(t)
	s := &multiExportStub{}
	stubMultiExport(t, s)
	var buf strings.Builder
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Repo: "lib", Apply: true, InfoWriter: &buf}))
	require.Contains(t, buf.String(), "nothing was applied")
	require.Empty(t, s.checked)
	require.Empty(t, s.applied)
}

func TestExportApplyWithMergeSaysTheFailedRepoMayBeChanged(t *testing.T) {
	restoreExportChangesVars(t)
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		return []byte("error: conflict"), errors.New("exit status 1")
	}
	err := applyPatchesToHost([]exportResult{{target: exportTarget{name: "app", hostDir: "/src/app"}, patch: []byte("a")}}, true)
	require.ErrorContains(t, err, "may now hold conflict markers")
}
