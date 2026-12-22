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

type unexportedCheckStub struct {
	calls     [][]string
	reverse   [][]string
	onHost    bool
	patch     string
	diag      string
	exportErr error
}

func stubUnexportedCheckVM(t *testing.T, home string, s *unexportedCheckStub) {
	t.Helper()
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copied: true, source: "/src/lib"} })
	origRevParse, origOutput, origContainer, origApply := runHostGitRevParse, runShellOutput, runExportContainer, runHostGitApply
	t.Cleanup(func() {
		runHostGitRevParse, runShellOutput, runExportContainer, runHostGitApply = origRevParse, origOutput, origContainer, origApply
	})
	origList := runRsyncList
	t.Cleanup(func() { runRsyncList = origList })
	runRsyncList = func(...string) ([]byte, error) { return nil, nil }
	runHostGitRevParse = func(string) ([]byte, error) { return []byte(strings.Repeat("a", 40) + "\n"), nil }
	runShellOutput = func(string, ...string) ([]byte, []byte, error) { return []byte(home + "\n"), nil, nil }
	runExportContainer = func(_ string, _ []byte, args ...string) ([]byte, []byte, error) {
		s.calls = append(s.calls, args)
		return []byte(s.patch), []byte(s.diag), s.exportErr
	}
	runHostGitApply = func(dir string, patch []byte, args ...string) ([]byte, error) {
		s.reverse = append(s.reverse, append([]string{dir, string(patch)}, args...))
		if s.onHost {
			return nil, nil
		}
		return []byte("error: patch does not apply"), errors.New("exit status 1")
	}
}

func TestUnexportedCheckExportsThatRepoOnlyAndComparesWithTheHostFolder(t *testing.T) {
	home := t.TempDir()
	cfg := config.Config{MainRepo: "app", Name: "bubble-app-0000000000000000", ContainerdUser: "wanderer", SandboxDir: t.TempDir()}
	lib := config.Repo{Name: "lib", Path: "/src/lib", Writable: true}
	check := func(s *unexportedCheckStub) error {
		stubUnexportedCheckVM(t, home, s)
		return refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy")
	}

	clean := &unexportedCheckStub{diag: untrackedMarker + "\n"}
	require.NoError(t, check(clean))
	require.Len(t, clean.calls, 1)
	args := strings.Join(clean.calls[0], " ")
	require.Contains(t, args, "-v "+home+"/workspace.repos/lib:/home/wanderer/bubble/lib ")
	require.Contains(t, args, "DRY_RUN= ")
	require.Contains(t, args, "NO_UNTRACKED= ", "untracked files are work too")
	require.NotContains(t, args, "/workspace:", "only the repo being checked may be mounted")
	require.Empty(t, clean.reverse, "an empty patch needs no host check")

	changed := &unexportedCheckStub{patch: "diff --git a/x b/x\n", diag: " 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n"}
	require.EqualError(t, check(changed), "refused (1 file changed, 1 insertion(+)) — remedy")
	require.Equal(t, [][]string{{"/src/lib", "diff --git a/x b/x\n", "--reverse", "--check"}}, changed.reverse)

	applied := &unexportedCheckStub{patch: "diff --git a/x b/x\n", diag: " 1 file changed, 1 insertion(+)\n" + untrackedMarker + "\n", onHost: true}
	require.NoError(t, check(applied), "changes the host folder already holds, committed or not, are not lost")

	untracked := &unexportedCheckStub{patch: "diff --git a/new.txt b/new.txt\n", diag: untrackedMarker + "\nnew.txt\n"}
	require.ErrorContains(t, check(untracked), "untracked files")

	diverged := &unexportedCheckStub{diag: headMismatchMarker + ": container=x host=y\n", exportErr: errors.New("exit status 17")}
	require.EqualError(t, check(diverged), "refused: its history no longer contains the host commit aaaaaaaaaaaa — remedy")

	broken := &unexportedCheckStub{diag: "fatal: not a git repository\n", exportErr: fakeExitError(128)}
	err := check(broken)
	require.ErrorContains(t, err, "refused: could not check it for changes (")
	require.ErrorContains(t, err, "not a git repository")
	require.True(t, strings.HasSuffix(err.Error(), " — remedy"), "a check that cannot run must still name the way out: %v", err)

	unfinished := &unexportedCheckStub{}
	stubUnexportedCheckVM(t, home, unfinished)
	stubRepoProbe(t, func() addedRepoState { return addedRepoState{copying: true} })
	require.NoError(t, refuseUnexportedRepoChanges("bubble-app-0000000000000000", cfg, lib, "refused", "remedy"), "an unfinished copy holds no work to lose")
	require.Empty(t, unfinished.calls)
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
	origNumstat := runHostGitApplyNumstat
	t.Cleanup(func() { runHostGitApplyNumstat = origNumstat })
	origList := runRsyncList
	t.Cleanup(func() { runRsyncList = origList })
	runRsyncList = func(...string) ([]byte, error) { return nil, nil }
	runHostGitApplyNumstat = func(patch []byte, _ bool) ([]byte, error) {
		var out strings.Builder
		for _, line := range strings.Split(string(patch), "\n") {
			if name, ok := strings.CutPrefix(line, "delete "); ok {
				out.WriteString("0\t1\t" + name + "\x00")
			}
		}
		return []byte(out.String()), nil
	}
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
	runExportContainer = func(_ string, _ []byte, args ...string) ([]byte, []byte, error) {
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

	buf.Reset()
	require.NoError(t, ExportChanges(cfg.Name, cfg, "/src/app", ExportOptions{Apply: true, InfoWriter: &buf}))
	require.Contains(t, buf.String(), "no changes found to export — nothing was applied")
	require.NotContains(t, buf.String(), "changes applied")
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
