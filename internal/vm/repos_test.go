package vm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
	}}
	markers := filepath.Join(home, workspaceSentinelDirName, cfg.Name+addedReposSuffix)
	require.NoError(t, os.MkdirAll(filepath.Join(markers, "libs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(markers, "done"), []byte("/src/done\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(markers, "done.commit"), []byte(strings.Repeat("a", 40)+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(markers, "libs", "c"), []byte("/src/it's c\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(markers, "half.copying"), nil, 0o644))

	states, err := probeAddedRepos("bubble-x", cfg)
	require.NoError(t, err)
	require.Equal(t, addedRepoState{copied: true, source: "/src/done", commit: strings.Repeat("a", 40)}, states["done"])
	require.Equal(t, addedRepoState{copied: true, source: "/src/it's c"}, states["libs/c"])
	require.Equal(t, addedRepoState{copying: true}, states["half"])
	require.Equal(t, addedRepoState{}, states["never"])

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
