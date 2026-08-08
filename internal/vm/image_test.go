package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/preset"
)

const testVMName = "bubble-testimg-0000000000000000"

func testConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New(testVMName)
	require.NoError(t, err)
	return cfg
}

// markerHashFor is the hash a fresh build of cfg would write to line 1.
func markerHashFor(t *testing.T, cfg config.Config) string {
	t.Helper()
	src, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err)
	return src.Hash(cfg)
}

// renderedDefault is the Dockerfile the default (no -f) path builds from.
func renderedDefault(t *testing.T, cfg config.Config) []byte {
	t.Helper()
	out, err := resolveDockerfileBytes(cfg)
	require.NoError(t, err)
	return out
}

func TestBuildImage_SuccessWritesMarkerAfterFullSequence(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	var copiedFileContents []byte
	var probeArgs []string

	cfg := testConfig(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "mkdir -p '/tmp/bubble-agent'"):
			order = append(order, "mkdir")
			return nil, nil
		case strings.Contains(joined, "nerdctl build"):
			order = append(order, "build")
			return nil, nil
		case strings.Contains(joined, "nerdctl run --rm --user root bubble-agent sh -lc"):
			order = append(order, "probe")
			probeArgs = append([]string(nil), args...)
			return nil, nil
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser):
			order = append(order, "discover-uid")
			return []byte("1001\n"), nil
		case strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			order = append(order, "discover-gid")
			return []byte("1001\n"), nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		b, err := os.ReadFile(src)
		require.NoError(t, err)
		copiedFileContents = b
		return nil, nil
	}

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.NoError(t, err)

	require.Equal(t, []string{"mkdir", "copy", "build", "probe", "discover-uid", "discover-gid"}, order)
	require.Equal(t, renderedDefault(t, cfg), copiedFileContents, "staged file must be byte-identical to the rendered Dockerfile")

	probeJoined := strings.Join(probeArgs, " ")
	require.Contains(t, probeJoined, "--user root",
		"probe container must run as root so `su` can drop to the run-user without a password; otherwise the image's non-root USER makes su auth-fail and HOME_NOT_WRITABLE false-positives")
	userIdx := indexOf(probeArgs, "--user")
	tagIdx := indexOf(probeArgs, "bubble-agent")
	require.NotEqual(t, -1, userIdx, "probe must pass --user")
	require.NotEqual(t, -1, tagIdx, "probe must reference the image tag")
	require.Less(t, userIdx, tagIdx, "--user root must precede the image tag in the probe run args")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.NoError(t, statErr, "marker file must exist after a successful build")

	cacheContents, readErr := os.ReadFile(cfg.RunUserIDsCachePath())
	require.NoError(t, readErr, "run-user-ids cache file must exist after a successful build")
	require.Equal(t, "1001:1001\n", string(cacheContents))

	markerContents, markerReadErr := os.ReadFile(cfg.ImageBuiltMarkerPath())
	require.NoError(t, markerReadErr)
	expectedHash := markerHashFor(t, cfg)
	require.Equal(t, expectedHash, strings.SplitN(string(markerContents), "\n", 2)[0])
}

func TestBuildImage_WritesBuildLog(t *testing.T) {
	t.Run("success writes transcript at 0600", func(t *testing.T) {
		origShell, origCopy := runShellExec, runCopy
		t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

		cfg := testConfig(t)
		const transcript = "STEP 1/5 FROM debian\nSTEP 5/5 done\n"

		runShellExec = func(name string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "nerdctl build"):
				return []byte(transcript), nil
			case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
				return []byte("1001\n"), nil
			default:
				return nil, nil
			}
		}
		runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

		require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))

		info, statErr := os.Stat(cfg.BuildLogPath())
		require.NoError(t, statErr, "build.log must exist after a successful build")
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "build.log must be 0600")

		got, readErr := os.ReadFile(cfg.BuildLogPath())
		require.NoError(t, readErr)
		require.Equal(t, transcript, string(got), "build.log must hold exactly the nerdctl build transcript")
	})

	t.Run("failure still writes transcript and error names the path", func(t *testing.T) {
		origShell, origCopy := runShellExec, runCopy
		t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

		cfg := testConfig(t)
		const partial = "STEP 1/5 FROM debian\nerror: build failed midway\n"

		runShellExec = func(name string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "nerdctl build") {
				return []byte(partial), fakeExitError(1)
			}
			return nil, nil
		}
		runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

		err := buildImage("bubble-testimg-0000000000000000", cfg)
		require.Error(t, err)
		require.Contains(t, err.Error(), cfg.BuildLogPath(), "the build failure error must name the build.log path")

		got, readErr := os.ReadFile(cfg.BuildLogPath())
		require.NoError(t, readErr, "build.log must still be written on a failed build")
		require.Equal(t, partial, string(got), "build.log must hold the partial transcript from the failed build")
	})

	t.Run("truncates on rebuild", func(t *testing.T) {
		origShell, origCopy := runShellExec, runCopy
		t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

		cfg := testConfig(t)
		transcript := "first build transcript\n"

		runShellExec = func(name string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "nerdctl build"):
				return []byte(transcript), nil
			case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
				return []byte("1001\n"), nil
			default:
				return nil, nil
			}
		}
		runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

		require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))

		transcript = "second build transcript\n"
		require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))

		got, readErr := os.ReadFile(cfg.BuildLogPath())
		require.NoError(t, readErr)
		require.Equal(t, "second build transcript\n", string(got), "build.log must be truncated per build attempt, not appended")
	})
}

func TestBuildImage_SharedModeStagesPerProjectContext(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)

	capture := func(projectName string) (mkdirCmd, copyDest, buildContext string) {
		cfg, err := config.New(projectName)
		require.NoError(t, err)

		runShellExec = func(name string, args ...string) ([]byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "mkdir -p"):
				mkdirCmd = joined
			case strings.Contains(joined, "nerdctl build"):
				buildContext = args[len(args)-1]
			case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
				return []byte("1001\n"), nil
			}
			return nil, nil
		}
		runCopy = func(src, dst string) ([]byte, error) {
			copyDest = dst
			return nil, nil
		}

		require.NoError(t, buildImage(SharedVMName, cfg))
		return mkdirCmd, copyDest, buildContext
	}

	mkdirA, copyA, ctxA := capture("bubble-proja-1111111111111111")
	mkdirB, copyB, ctxB := capture("bubble-projb-2222222222222222")

	require.Equal(t, "/tmp/bubble-proja-1111111111111111", ctxA, "shared-mode build context must be keyed by the per-project image tag")
	require.Equal(t, "/tmp/bubble-projb-2222222222222222", ctxB)
	require.NotEqual(t, ctxA, ctxB, "two projects building in the shared VM must use distinct build-context dirs")

	require.Equal(t, SharedVMName+":/tmp/bubble-proja-1111111111111111/Dockerfile", copyA)
	require.Equal(t, SharedVMName+":/tmp/bubble-projb-2222222222222222/Dockerfile", copyB)
	require.NotEqual(t, copyA, copyB, "each project must stage its Dockerfile to its own per-project destination")

	require.Contains(t, mkdirA, "/tmp/bubble-proja-1111111111111111")
	require.Contains(t, mkdirB, "/tmp/bubble-projb-2222222222222222")
	require.NotContains(t, ctxA, "/tmp/bubble-agent", "shared-mode must not fall back to the shared singleton context")
	require.NotContains(t, ctxB, "/tmp/bubble-agent")
}

func TestBuildImage_CleansUpStagingDirAfterBuild(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	var cleaned bool
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "rm -rf '/tmp/bubble-agent'"):
			cleaned = true
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))
	require.True(t, cleaned, "staging dir must be removed after the build to avoid unbounded /tmp growth in the long-lived shared VM")
}

func TestBuildImage_CustomDockerfileStagesUserBytes(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	custom := []byte("FROM debian:bookworm-slim\nRUN echo distinctive-custom-marker\n")
	path := filepath.Join(t.TempDir(), "Custom.Dockerfile")
	require.NoError(t, os.WriteFile(path, custom, 0o644))

	var copied []byte
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "id -u"):
			return []byte("1001\n"), nil
		case strings.Contains(joined, "id -g"):
			return []byte("1001\n"), nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		b, err := os.ReadFile(src)
		require.NoError(t, err)
		copied = b
		return nil, nil
	}

	cfg := testConfig(t)
	cfg.DockerfilePath = path
	require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))
	require.Equal(t, custom, copied, "staged file must be byte-identical to the custom Dockerfile")

	markerContents, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	require.NoError(t, err)
	expectedHash := imageSourceHash(custom, nil, cfg.ContainerdUser, extractBaseImageRef(custom), cfg.Presets)
	require.Equal(t, expectedHash, strings.SplitN(string(markerContents), "\n", 2)[0])
}

// twoStageCfg is `-f` plus a preset selection — the only combination that
// triggers D-14's two-stage build.
func twoStageCfg(t *testing.T) (config.Config, []byte) {
	t.Helper()
	custom := []byte("FROM debian:bookworm-slim\nRUN echo distinctive-custom-marker\nUSER root\n")
	path := filepath.Join(t.TempDir(), "Custom.Dockerfile")
	require.NoError(t, os.WriteFile(path, custom, 0o644))

	cfg := testConfig(t)
	cfg.DockerfilePath = path
	cfg.Presets = []preset.Preset{syntheticPreset(t, "alpha", []string{".local/bin"}, "echo install-alpha", "echo verify-alpha")}
	return cfg, custom
}

func TestBuildImage_TwoStage(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg, custom := twoStageCfg(t)
	const baseTag = "bubble-agent-base"
	stagingDir := "/tmp/bubble-agent"

	var order []string
	var builds [][]string
	var probeArgs []string
	copied := map[string][]byte{}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "mkdir -p "+shellSingleQuote(stagingDir)):
			order = append(order, "mkdir")
		case strings.Contains(joined, "nerdctl build"):
			order = append(order, "build")
			builds = append(builds, append([]string(nil), args...))
		case strings.Contains(joined, "nerdctl run --rm --user root"):
			order = append(order, "probe")
			probeArgs = append([]string(nil), args...)
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser):
			order = append(order, "discover-uid")
			return []byte("1001\n"), nil
		case strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			order = append(order, "discover-gid")
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		b, err := os.ReadFile(src)
		require.NoError(t, err)
		copied[dst[strings.LastIndex(dst, "/")+1:]] = b
		return nil, nil
	}

	require.NoError(t, buildImage(testVMName, cfg))

	// Both builds and the probe happen, in this order: stage 1, probe, stage 2.
	require.Equal(t,
		[]string{"mkdir", "copy", "copy", "copy", "copy", "build", "probe", "build", "discover-uid", "discover-gid"},
		order)

	// Stage 1 is the user's file, byte-for-byte unmodified — the literal proof
	// of Phase 8's raw-build contract, retargeted at stage 1 (D-14).
	require.Equal(t, custom, copied["Dockerfile"], "stage 1 must stage the custom Dockerfile byte-for-byte")

	// Both artifacts plus the preset scripts live under the ONE per-tag staging
	// dir the deferred cleanup removes (T-19-18).
	require.Contains(t, copied, stageTwoDockerfileName)
	require.Contains(t, copied, "00-alpha.install.sh")
	require.Contains(t, copied, "00-alpha.verify.sh")
	require.Len(t, copied, 4)

	stageTwo := string(copied[stageTwoDockerfileName])
	require.True(t, strings.HasPrefix(stageTwo, "FROM "+baseTag+"\nUSER "+cfg.ContainerdUser+"\n"),
		"stage 2 must re-assert the run user immediately after the FROM even though stage 1 ended on USER root (D-15)")

	require.Len(t, builds, 2)
	stageOneBuild := strings.Join(builds[0], " ")
	require.Contains(t, stageOneBuild, "-f "+stagingDir+"/Dockerfile ")
	require.Contains(t, stageOneBuild, "-t "+baseTag)
	require.Contains(t, stageOneBuild, "--build-arg RUN_USER="+cfg.ContainerdUser,
		"Phase 8's contract implies the user may rely on RUN_USER in their own file")
	require.NotContains(t, stageOneBuild, "-t bubble-agent ")

	stageTwoBuild := strings.Join(builds[1], " ")
	require.Contains(t, stageTwoBuild, "-f "+stagingDir+"/"+stageTwoDockerfileName)
	require.Contains(t, stageTwoBuild, "-t bubble-agent ")
	require.NotContains(t, stageTwoBuild, baseTag, "stage 2 tags the final image, not the base")

	// The run contract is probed against stage 1, before any preset work.
	require.Contains(t, strings.Join(probeArgs, " "), baseTag)
	require.NotContains(t, strings.Join(probeArgs, " "), "root bubble-agent sh")

	markerBytes, err := os.ReadFile(cfg.ImageBuiltMarkerPath())
	require.NoError(t, err)
	require.Equal(t, markerHashFor(t, cfg), markerLine(markerBytes, markerLineHash))
}

func TestBuildImage_TwoStage_ProbeFailureSkipsStageTwo(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg, _ := twoStageCfg(t)

	builds := 0
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl build"):
			builds++
		case strings.Contains(joined, "nerdctl run --rm --user root"):
			return []byte("MISSING_USER\n"), fakeExitError(1)
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			t.Fatal("UID/GID discovery must not run after a probe failure")
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	err := buildImage(testVMName, cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), cfg.DockerfilePath,
		"the checklist must name the user's file, since stage 1 is what failed the run contract")
	require.Equal(t, 1, builds, "a failed run-contract probe must abort before the preset stage is built")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr), "marker must not be written when the probe fails")
}

// RESEARCH Pitfall 10: stage 2's first FROM is <tag>-base, a local naming
// artifact. Feeding it to the hash would make the fromRef component constant
// and useless, so fromRef is read from the user's raw file on the `-f` path.
func TestImageSourceHash_FromRefUsesUserDockerfile(t *testing.T) {
	cfg, custom := twoStageCfg(t)

	src, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err)
	require.True(t, src.TwoStage)

	require.Equal(t, "debian:bookworm-slim", src.FromRef, "fromRef comes from the user's own FROM")
	require.Equal(t, extractBaseImageRef(custom), src.FromRef)
	require.NotEqual(t, baseImageTagFor(testVMName, cfg), src.FromRef)
	require.Equal(t, baseImageTagFor(testVMName, cfg), extractBaseImageRef(src.Stage2),
		"stage 2 really does FROM the base tag — it is just not what the hash records")

	// Changing the user's base image moves the hash; the stage-2 artifact alone
	// could never express that, since its FROM never changes.
	before := src.Hash(cfg)
	require.NoError(t, os.WriteFile(cfg.DockerfilePath,
		[]byte("FROM ubuntu:24.04\nRUN echo distinctive-custom-marker\nUSER root\n"), 0o644))
	after, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err)
	require.NotEqual(t, before, after.Hash(cfg))
	require.Equal(t, "ubuntu:24.04", after.FromRef)
}

// The two-stage build is entered only when BOTH a custom Dockerfile and a
// preset selection are present. `-f` alone must stay the single raw build Phase
// 8 specified — no bubble-authored USER or WORKDIR layered over a user image
// nobody asked to modify.
func TestBuildImage_CustomDockerfileWithoutPresetsStaysSingleStage(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg, _ := twoStageCfg(t)
	cfg.Presets = nil

	var builds [][]string
	var probeArgs []string
	copied := map[string][]byte{}
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl build"):
			builds = append(builds, append([]string(nil), args...))
		case strings.Contains(joined, "nerdctl run --rm --user root"):
			probeArgs = append([]string(nil), args...)
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		b, err := os.ReadFile(src)
		require.NoError(t, err)
		copied[dst[strings.LastIndex(dst, "/")+1:]] = b
		return nil, nil
	}

	require.NoError(t, buildImage(testVMName, cfg))

	require.Len(t, builds, 1, "`-f` without --preset must not gain a second build")
	require.Contains(t, strings.Join(builds[0], " "), "-t bubble-agent ")
	require.NotContains(t, strings.Join(builds[0], " "), "-base")
	require.NotContains(t, copied, stageTwoDockerfileName)
	require.Contains(t, strings.Join(probeArgs, " "), "root bubble-agent sh",
		"the single-stage probe still targets the final tag")

	src, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, src.TwoStage)
	require.Empty(t, src.Stage2)
}

func TestFA02Hint(t *testing.T) {
	// The three BuildKit diagnostics that identify an unresolved local FROM.
	for _, out := range []string{
		"ERROR: failed to solve: failed to resolve source metadata for docker.io/library/bubble-agent-base:latest",
		"pull access denied, repository does not exist",
		"docker.io/library/bubble-agent-base: not found",
	} {
		hint := fa02Hint("bubble-agent-base", []byte(out))
		require.NotEmpty(t, hint, "a local-FROM resolution failure must identify itself")
		require.Contains(t, hint, "bubble-agent-base")
		require.Contains(t, hint, "--namespace buildkit")
		require.Contains(t, hint, "buildkitd.toml")
	}

	require.Empty(t, fa02Hint("bubble-agent-base", []byte("RUN sh -eu /tmp/00-alpha.install.sh\nnpm ERR! 404")),
		"an ordinary preset install failure must not be mislabelled as the BuildKit limit")
}

func TestBuildImage_ProbeFailureAbortsWithChecklist(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	idCalled := false
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "mkdir -p '/tmp/bubble-agent'"):
			return nil, nil
		case strings.Contains(joined, "nerdctl build"):
			return nil, nil
		case strings.Contains(joined, "nerdctl run --rm --user root bubble-agent sh -lc"):
			return []byte("MISSING_USER\nHOME_NOT_WRITABLE\n"), fakeExitError(1)
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser), strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			idCalled = true
			return []byte("1001\n"), nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), cfg.ContainerdUser)
	require.False(t, idCalled, "UID/GID discovery must not run after a probe failure")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr), "marker must not be written when the probe fails")
	_, cacheStatErr := os.Stat(cfg.RunUserIDsCachePath())
	require.True(t, os.IsNotExist(cacheStatErr), "UID/GID cache must not be written when the probe fails")
}

func TestBuildImage_RebuildRefreshesRunUserCache(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("9999:8888\n"), 0o644))

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser):
			return []byte("1234\n"), nil
		case strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser):
			return []byte("5678\n"), nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))

	cacheContents, err := os.ReadFile(cfg.RunUserIDsCachePath())
	require.NoError(t, err)
	require.Equal(t, "1234:5678\n", string(cacheContents))
}

func TestBuildImage_MkdirFailureNeverWritesMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		return nil, errors.New("mkdir boom")
	}
	runCopy = func(src, dst string) ([]byte, error) {
		t.Fatal("runCopy must not be called when mkdir fails")
		return nil, nil
	}

	cfg := testConfig(t)
	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to prepare build context")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
}

func TestBuildImage_CopyFailureNeverWritesMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	buildCalled := false
	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "nerdctl" {
			buildCalled = true
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, errors.New("copy boom")
	}

	cfg := testConfig(t)
	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to copy Dockerfile")
	require.False(t, buildCalled, "nerdctl build must never run after a copy failure")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
}

func TestBuildImage_BuildFailureNeverWritesMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if len(args) > 1 && args[1] == "nerdctl" {
			return nil, errors.New("build boom")
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, nil
	}

	cfg := testConfig(t)
	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to build bubble-agent image")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
}

func TestBuildImage_UIDDiscoveryFailureNeverWritesMarkerOrCache(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "mkdir -p '/tmp/bubble-agent'") {
			return nil, nil
		}
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) {
			return nil, errors.New("uid discovery boom")
		}
		return nil, nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, nil
	}

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to discover sandbox user UID")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
	_, cacheStatErr := os.Stat(cfg.RunUserIDsCachePath())
	require.True(t, os.IsNotExist(cacheStatErr))
}

func TestBuildImage_GIDDiscoveryFailureNeverWritesMarkerOrCache(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.Contains(joined, "mkdir -p '/tmp/bubble-agent'") {
			return nil, nil
		}
		if strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return nil, errors.New("gid discovery boom")
		}
		return []byte("1001\n"), nil
	}
	runCopy = func(src, dst string) ([]byte, error) {
		return nil, nil
	}

	err := buildImage("bubble-testimg-0000000000000000", cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to discover sandbox user GID")

	_, statErr := os.Stat(cfg.ImageBuiltMarkerPath())
	require.True(t, os.IsNotExist(statErr))
	_, cacheStatErr := os.Stat(cfg.RunUserIDsCachePath())
	require.True(t, os.IsNotExist(cacheStatErr))
}

func TestReadRunUserIDs_MalformedContentReturnsError(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.RunUserIDsCachePath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.RunUserIDsCachePath(), []byte("not-valid-content\n"), 0o644))

	uid, gid, err := readRunUserIDs(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Empty(t, uid)
	require.Empty(t, gid)
}

func TestReadRunUserIDs_MissingFileReturnsError(t *testing.T) {
	cfg := testConfig(t)

	uid, gid, err := readRunUserIDs(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bubble: error:")
	require.Empty(t, uid)
	require.Empty(t, gid)
}

func TestImageMarkerIsCurrent_MissingReturnsFalseNoError(t *testing.T) {
	cfg := testConfig(t)

	current, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, current)
}

func TestImageMarkerIsCurrent_OldFormatTimestampOnlyIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("2026-07-18T10:00:00Z\n"), 0o644))

	current, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, current)
}

func TestImageMarkerIsCurrent_MatchingHashIsCurrent(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	hash := markerHashFor(t, cfg)
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(hash+"\nsome-timestamp\n"), 0o644))

	current, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.True(t, current)
}

// D-10's behavioral break, pinned: a marker written for one selection is stale
// for any other, so changing (or dropping) --preset forces a rebuild.
func TestImageMarkerIsCurrent_SelectionChangeIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))

	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	withPreset := cfg
	withPreset.Presets = []preset.Preset{claude}

	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(markerHashFor(t, withPreset)+"\nts\n"), 0o644))

	bare, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, bare, "dropping the selection must mark the marker stale")

	selected, err := imageMarkerIsCurrent(testVMName, withPreset)
	require.NoError(t, err)
	require.True(t, selected)
}

func TestBuildImage_StagesPresetScriptsAndWritesFourLineMarker(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cfg.Presets = []preset.Preset{claude}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) || strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return []byte("1001\n"), nil
		}
		return nil, nil
	}

	copied := map[string][]byte{}
	runCopy = func(src, dst string) ([]byte, error) {
		b, readErr := os.ReadFile(src)
		require.NoError(t, readErr)
		copied[dst[strings.LastIndex(dst, "/")+1:]] = b
		return nil, nil
	}

	require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))

	require.Contains(t, copied, "Dockerfile")
	require.Contains(t, copied, "00-claude-code.install.sh")
	require.Contains(t, copied, "00-claude-code.verify.sh")
	require.Len(t, copied, 3, "the build context holds the Dockerfile plus one file per preset script")

	require.Contains(t, string(copied["00-claude-code.install.sh"]), "npm install -g @anthropic-ai/claude-code")
	require.Contains(t, string(copied["00-claude-code.verify.sh"]), "claude --version")
	require.Contains(t, string(copied["Dockerfile"]), "COPY 00-claude-code.install.sh /tmp/00-claude-code.install.sh")
	require.Contains(t, string(copied["Dockerfile"]), "RUN sh -eu /tmp/00-claude-code.install.sh")

	markerContents, readErr := os.ReadFile(cfg.ImageBuiltMarkerPath())
	require.NoError(t, readErr)
	lines := strings.Split(strings.TrimSuffix(string(markerContents), "\n"), "\n")
	require.Len(t, lines, 4, "the marker is four lines: hash, timestamp, selection, custom Dockerfile path")
	require.Equal(t, markerHashFor(t, cfg), lines[0])
	require.NotEmpty(t, lines[1])
	require.Equal(t, "claude-code", lines[2], "line 3 names the selection this image was built from")
	require.Equal(t, "", lines[3], "line 4 is empty on the default path")
}

func TestBuildImage_BareDefaultMarkerSelectionLineIsEmpty(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) || strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	copies := 0
	runCopy = func(src, dst string) ([]byte, error) { copies++; return nil, nil }

	require.NoError(t, buildImage("bubble-testimg-0000000000000000", cfg))
	require.Equal(t, 1, copies, "with no presets the build context holds only the Dockerfile")

	markerContents, readErr := os.ReadFile(cfg.ImageBuiltMarkerPath())
	require.NoError(t, readErr)
	lines := strings.Split(strings.TrimSuffix(string(markerContents), "\n"), "\n")
	require.Len(t, lines, 4)
	require.Equal(t, "", lines[2], "an empty selection writes an empty line 3")
}

func TestImageMarkerIsCurrent_LegacyVersionMarkerIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\nsome-timestamp\n"), 0o644))

	current, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, current)
}

func TestImageMarkerIsCurrent_SourceSwitchIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))

	custom := []byte("FROM debian:bookworm-slim\nRUN echo A\n")
	pathA := filepath.Join(t.TempDir(), "A.Dockerfile")
	require.NoError(t, os.WriteFile(pathA, custom, 0o644))
	cfgA := cfg
	cfgA.DockerfilePath = pathA

	hashA := imageSourceHash(custom, nil, cfgA.ContainerdUser, extractBaseImageRef(custom), cfgA.Presets)
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(hashA+"\nts\n"), 0o644))

	current, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, current)

	currentA, err := imageMarkerIsCurrent(testVMName, cfgA)
	require.NoError(t, err)
	require.True(t, currentA)
}

// writeMarkerFor writes the marker a real build of cfg would write.
func writeMarkerFor(t *testing.T, markerPath string, cfg config.Config) {
	t.Helper()
	src, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(markerPath), 0o755))
	require.NoError(t, os.WriteFile(markerPath, []byte(renderMarker(src, cfg)), 0o644))
}

func withPresets(cfg config.Config, presets ...preset.Preset) config.Config {
	cfg.Presets = presets
	return cfg
}

// D-11/D-16: the selection is part of the image's identity, and its ORDER is
// part of the selection.
func TestImageMarkerIsCurrent_SelectionChange(t *testing.T) {
	cfg := testConfig(t)
	a, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	b, err := preset.LoadBuiltin("cursor-agent")
	require.NoError(t, err)

	writeMarkerFor(t, cfg.ImageBuiltMarkerPath(), withPresets(cfg, a, b))

	cases := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"the selection it was built from", withPresets(cfg, a, b), true},
		{"the same set in a different order", withPresets(cfg, b, a), false},
		{"a subset", withPresets(cfg, a), false},
		{"a superset in a different position", withPresets(cfg, b, a, a), false},
		{"the empty selection", cfg, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := imageMarkerIsCurrent(testVMName, tc.cfg)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// Every legacy marker predates the v3-presets version bump, so it can never
// match — the intended one-time global rebuild, with no format migration.
func TestImageMarkerIsCurrent_LegacyTwoLineMarkerIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	legacy := "deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef\n2026-07-18T10:00:00Z\n"
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(legacy), 0o644))

	// It hydrates to an empty selection and an empty Dockerfile path rather
	// than erroring.
	hydrated := hydrateFromMarker(cfg)
	require.Empty(t, hydrated.Presets)
	require.Empty(t, hydrated.DockerfilePath)

	for _, check := range []func() (bool, error){
		func() (bool, error) { return imageMarkerIsCurrent(testVMName, cfg) },
		func() (bool, error) { return ImageMarkerIsCurrent(testVMName, cfg) },
	} {
		current, err := check()
		require.NoError(t, err)
		require.False(t, current)
	}
}

// The Pitfall 2 fix, stated as the disagreement it is: for the SAME cfg the
// observer says current and the launch path says stale, because they are
// answering different questions.
func TestImageMarkerHydration_StatusPath(t *testing.T) {
	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cursor, err := preset.LoadBuiltin("cursor-agent")
	require.NoError(t, err)

	writeMarkerFor(t, cfg.ImageBuiltMarkerPath(), withPresets(cfg, claude, cursor))

	// cfg carries NO selection — exactly what `bubble status` builds.
	observed, err := ImageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.True(t, observed, "the observer must recompute against the selection the image was built from")

	launch, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.False(t, launch, "the launch path must still see a bare `bubble shell` as a rebuild")

	hydrated := hydrateFromMarker(cfg)
	require.Len(t, hydrated.Presets, 2)
	require.Equal(t, []string{"claude-code", "cursor-agent"}, []string{hydrated.Presets[0].SourceRef(), hydrated.Presets[1].SourceRef()},
		"hydration preserves selection order")
}

// The pre-existing `-f` currency bug's regression guard (D-38): status never
// sets DockerfilePath, so every `-f` sandbox reported `Marker current: no`
// forever. Marker line 4 is what fixes it.
func TestImageMarkerHydration_CustomDockerfile(t *testing.T) {
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)

	cases := []struct {
		name    string
		presets []preset.Preset
	}{
		// The literal pre-existing bug: `-f` alone, no presets, single stage.
		{"-f alone", nil},
		// And the two-stage path this plan adds.
		{"-f with a preset", []preset.Preset{claude}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := twoStageCfg(t)
			cfg.Presets = tc.presets
			writeMarkerFor(t, cfg.ImageBuiltMarkerPath(), cfg)

			// Exactly what `bubble status` builds: same paths, no selection, no -f.
			observer := cfg
			observer.Presets = nil
			observer.DockerfilePath = ""

			hydrated := hydrateFromMarker(observer)
			require.Equal(t, cfg.DockerfilePath, hydrated.DockerfilePath, "line 4 carries the resolved custom Dockerfile path")
			require.Len(t, hydrated.Presets, len(tc.presets))

			current, err := ImageMarkerIsCurrent(testVMName, observer)
			require.NoError(t, err)
			require.True(t, current, "the observer must recompute against the custom Dockerfile the image was built from")

			stale, err := imageMarkerIsCurrent(testVMName, observer)
			require.NoError(t, err)
			require.False(t, stale, "the launch path still sees a preset-less, -f-less shell as a rebuild")

			// Editing the user's Dockerfile makes even the hydrated view stale.
			require.NoError(t, os.WriteFile(cfg.DockerfilePath, []byte("FROM debian:bookworm-slim\nRUN echo edited\n"), 0o644))
			afterEdit, err := ImageMarkerIsCurrent(testVMName, observer)
			require.NoError(t, err)
			require.False(t, afterEdit)
		})
	}
}

// A user preset file that is deleted or edited after the build must make the
// image report stale, not make status error out.
func TestImageMarkerHydration_MissingUserPresetDegradesToStale(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "my-agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte("name: my-agent\ninstall: echo hi\n"), 0o644))

	p, err := preset.LoadFile(path)
	require.NoError(t, err)
	require.Equal(t, path, p.SourceRef())
	writeMarkerFor(t, cfg.ImageBuiltMarkerPath(), withPresets(cfg, p))

	current, err := ImageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err)
	require.True(t, current)

	require.NoError(t, os.Remove(path))
	require.Empty(t, hydrateFromMarker(cfg).Presets, "an unresolvable token is dropped, not fatal")
	afterDelete, err := ImageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err, "a vanished preset file must not make bubble status fail")
	require.False(t, afterDelete)
}

func TestParseSelectionLine(t *testing.T) {
	require.Empty(t, parseSelectionLine(""), "an empty line is no selection, never a one-element slice holding \"\"")
	require.Empty(t, parseSelectionLine("   "))
	require.Equal(t, []string{"claude-code"}, parseSelectionLine("claude-code"))
	require.Equal(t, []string{"claude-code", "cursor-agent"}, parseSelectionLine("claude-code, cursor-agent"))
	require.Equal(t, []string{"cursor-agent", "claude-code"}, parseSelectionLine("cursor-agent, claude-code"))
	require.Equal(t, []string{"/abs/path/my-agent.yaml", "claude-code"}, parseSelectionLine("/abs/path/my-agent.yaml, claude-code"))

	// selectionDisplay and parseSelectionLine are one round trip.
	a, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	b, err := preset.LoadBuiltin("cursor-agent")
	require.NoError(t, err)
	require.Equal(t, []string{"cursor-agent", "claude-code"},
		parseSelectionLine(selectionDisplay([]preset.Preset{b, a})))
}

func TestMarkerWrite_FourLines(t *testing.T) {
	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cursor, err := preset.LoadBuiltin("cursor-agent")
	require.NoError(t, err)

	t.Run("empty selection writes an empty line 3 and line 4", func(t *testing.T) {
		src, err := imageSourceFor(testVMName, cfg)
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSuffix(renderMarker(src, cfg), "\n"), "\n")
		require.Len(t, lines, 4)
		require.Equal(t, src.Hash(cfg), lines[markerLineHash])
		require.NotEmpty(t, lines[markerLineTimestamp])
		require.Equal(t, "", lines[markerLineSelection], "an empty selection writes an empty line, not the literal word none")
		require.Equal(t, "", lines[markerLineDockerfile])
	})

	t.Run("non-empty selection writes the joined tokens in order", func(t *testing.T) {
		sel := withPresets(cfg, cursor, claude)
		src, err := imageSourceFor(testVMName, sel)
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSuffix(renderMarker(src, sel), "\n"), "\n")
		require.Len(t, lines, 4)
		require.Equal(t, "cursor-agent, claude-code", lines[markerLineSelection])
		require.Equal(t, "", lines[markerLineDockerfile])
	})

	t.Run("the -f path writes the resolved Dockerfile path on line 4", func(t *testing.T) {
		two, _ := twoStageCfg(t)
		src, err := imageSourceFor(testVMName, two)
		require.NoError(t, err)
		lines := strings.Split(strings.TrimSuffix(renderMarker(src, two), "\n"), "\n")
		require.Len(t, lines, 4)
		require.Equal(t, "alpha", lines[markerLineSelection])
		require.Equal(t, two.DockerfilePath, lines[markerLineDockerfile])
	})
}

func TestMarkerLine(t *testing.T) {
	four := []byte("h\nts\nclaude-code\n/tmp/My.Dockerfile\n")
	require.Equal(t, "h", markerLine(four, markerLineHash))
	require.Equal(t, "claude-code", markerLine(four, markerLineSelection))
	require.Equal(t, "/tmp/My.Dockerfile", markerLine(four, markerLineDockerfile))

	// A legacy two-line marker reads as empty for the lines it lacks.
	legacy := []byte("h\nts\n")
	require.Equal(t, "h", markerLine(legacy, markerLineHash))
	require.Equal(t, "", markerLine(legacy, markerLineSelection))
	require.Equal(t, "", markerLine(legacy, markerLineDockerfile))

	require.Equal(t, "h", markerLine([]byte("h"), markerLineHash))
	require.Equal(t, "", markerLine(nil, markerLineHash))
}

func TestImageMarkerIsCurrent_ReadErrorPropagates(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(cfg.ImageBuiltMarkerPath(), 0o755))

	_, err := imageMarkerIsCurrent(testVMName, cfg)
	require.Error(t, err)
}

func TestResolveDockerfileBytes(t *testing.T) {
	cfg := testConfig(t)

	// The default path renders the embedded template rather than returning it
	// raw: the template carries actions that must not reach BuildKit.
	rendered, err := resolveDockerfileBytes(cfg)
	require.NoError(t, err)
	require.NotEqual(t, bubbleAgentDockerfile, rendered)
	require.NotContains(t, string(rendered), "{{", "no unexecuted template action may survive into the build context")
	require.Contains(t, string(rendered), "USER "+cfg.ContainerdUser)

	custom := []byte("FROM debian:bookworm-slim\nRUN echo custom\n")
	path := filepath.Join(t.TempDir(), "My.Dockerfile")
	require.NoError(t, os.WriteFile(path, custom, 0o644))
	cfg.DockerfilePath = path
	got, err := resolveDockerfileBytes(cfg)
	require.NoError(t, err)
	require.Equal(t, custom, got)

	missing := filepath.Join(t.TempDir(), "nope.Dockerfile")
	cfg.DockerfilePath = missing
	_, err = resolveDockerfileBytes(cfg)
	require.Error(t, err)
	require.Contains(t, err.Error(), missing)
}

func TestExtractBaseImageRef(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"simple", "FROM debian:bookworm-slim\n", "debian:bookworm-slim"},
		{"leading-comment", "# a comment\n\nFROM debian:bookworm-slim\n", "debian:bookworm-slim"},
		{"as-stage", "FROM node AS build\n", "node"},
		{"lowercase", "from x\n", "x"},
		{"empty", "", ""},
		{"no-from", "RUN echo hi\n", ""},
		{"embedded-default", string(bubbleAgentDockerfile), "$BUBBLE_BASE_IMAGE"},

		// The FINAL stage's base is what the produced image derives from.
		// Returning the first FROM handed `-f` users writing multi-stage builds a
		// FromRef that tracked their builder stage instead.
		{"multi-stage", "FROM golang:1.22 AS build\nRUN go build\n\nFROM debian:bookworm-slim\nCOPY --from=build /app /app\n", "debian:bookworm-slim"},
		{"multi-stage lowercase", "from node as build\nfrom alpine:3.20\n", "alpine:3.20"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, extractBaseImageRef([]byte(tc.in)))
		})
	}
}

// bufio.Scanner's 64 KiB default line cap made a long line — a minified RUN
// one-liner is not exotic — stop the scan, so FromRef silently degraded to a
// constant for exactly the Dockerfiles most likely to have such a line. The
// raised buffer fixes that case.
//
// The same fix then made a scan failure VETO the build, which was the wrong
// end of the trade. FromRef is redundant on the `-f` path — imageSourceHash
// already digests the whole file as Stage1 — so a scan failure must cost a
// redundant hash bit, not the user's sandbox.
func TestExtractBaseImageRef_LongLines(t *testing.T) {
	longRun := "RUN " + strings.Repeat("echo hello && ", 8000) + "true"
	require.Greater(t, len(longRun), 64*1024, "the fixture must exceed the scanner's default cap")

	t.Run("a long line before the FROM does not lose it", func(t *testing.T) {
		require.Equal(t, "debian:bookworm-slim",
			extractBaseImageRef([]byte("# c\n"+longRun+"\nFROM debian:bookworm-slim\n")),
			"a hash component must not silently become constant because of a long unrelated line")
	})

	t.Run("a line past even the raised cap degrades, it does not veto", func(t *testing.T) {
		huge := "RUN " + strings.Repeat("x", maxDockerfileLine+1)
		require.Equal(t, "", extractBaseImageRef([]byte(huge+"\nFROM debian:bookworm-slim\n")))
	})
}

// The property that actually matters: a Dockerfile BuildKit would accept must
// stay buildable. A single line past maxDockerfileLine used to make
// imageSourceFor — and therefore both imageMarkerIsCurrent and buildImage —
// return an error, so `bubble shell -f` aborted with "could not check
// image-built marker" on a file its own builder would have built fine.
//
// The hash still tracks that file: Stage1 is the whole Dockerfile, so editing
// the FROM line moves the hash even with FromRef empty. That is asserted here
// rather than assumed, because it is the entire justification for degrading.
func TestImageSourceFor_ADockerfileWithAnUnscannableLineStaysBuildable(t *testing.T) {
	cfg := testConfig(t)
	huge := "RUN " + strings.Repeat("x", maxDockerfileLine+1)

	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "My.Dockerfile")
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
		return p
	}

	cfg.DockerfilePath = write(huge + "\nFROM debian:bookworm-slim\n")
	src, err := imageSourceFor(testVMName, cfg)
	require.NoError(t, err, "a long line must not make an otherwise-buildable Dockerfile unusable")
	require.Equal(t, "", src.FromRef, "the ref degrades to empty rather than vetoing")

	current, err := imageMarkerIsCurrent(testVMName, cfg)
	require.NoError(t, err, "the currency check must not fail either — that is what aborted the launch")
	require.False(t, current)

	other := cfg
	other.DockerfilePath = write(huge + "\nFROM alpine:3.20\n")
	otherSrc, err := imageSourceFor(testVMName, other)
	require.NoError(t, err)
	require.NotEqual(t, src.Hash(cfg), otherSrc.Hash(other),
		"Stage1 is the whole file, so the FROM line still moves the hash without FromRef")
}

func TestImageSourceHash(t *testing.T) {
	a := preset.New("alpha", nil, nil, "echo a", "", "alpha", []byte("name: alpha\n"))

	base := imageSourceHash([]byte("FROM a\n"), nil, "wanderer", "a", nil)
	require.NotEmpty(t, base)
	require.Equal(t, base, imageSourceHash([]byte("FROM a\n"), nil, "wanderer", "a", nil))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM b\n"), nil, "wanderer", "a", nil))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM a\n"), nil, "other", "a", nil))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM a\n"), nil, "wanderer", "b", nil))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM a\n"), []byte("FROM x\n"), "wanderer", "a", nil))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM a\n"), nil, "wanderer", "a", []preset.Preset{a}))

	// Components are 0x00-separated, so no two different splits collide.
	require.NotEqual(t,
		imageSourceHash([]byte("FROM ab\n"), nil, "wanderer", "", nil),
		imageSourceHash([]byte("FROM a"), []byte("b\n"), "wanderer", "", nil))
}

func TestImageSourceHash_SelectionOrderSensitive(t *testing.T) {
	a := preset.New("alpha", nil, nil, "echo a", "", "alpha", []byte("name: alpha\n"))
	b := preset.New("beta", nil, nil, "echo b", "", "beta", []byte("name: beta\n"))

	df := []byte("FROM base\n")
	forward := imageSourceHash(df, nil, "wanderer", "base", []preset.Preset{a, b})
	reversed := imageSourceHash(df, nil, "wanderer", "base", []preset.Preset{b, a})

	require.NotEqual(t, forward, reversed,
		"reordering the same presets must move the hash, so a reorder marks the marker stale and forces a rebuild")
	require.Equal(t, forward, imageSourceHash(df, nil, "wanderer", "base", []preset.Preset{a, b}))
}

// The claude-code install moved out of the Dockerfile and into preset data; it
// must still reach the image, now only when the preset is selected.
func TestRenderedDockerfile_InstallsClaudeCodeCLIOnlyWhenSelected(t *testing.T) {
	cfg := testConfig(t)

	bare := string(renderedDefault(t, cfg))
	require.NotContains(t, bare, "claude-code", "a bare sandbox installs nothing")

	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cfg.Presets = []preset.Preset{claude}

	selected := string(renderedDefault(t, cfg))
	require.Contains(t, selected, "COPY 00-claude-code.install.sh /tmp/00-claude-code.install.sh")
	require.Contains(t, selected, "RUN sh -eu /tmp/00-claude-code.install.sh")
	require.Contains(t, selected, "RUN sh -eu /tmp/00-claude-code.verify.sh")

	// The commands themselves live in the staged scripts, byte-for-byte as the
	// pre-phase Dockerfile ran them.
	files := presetScriptFiles(cfg.Presets)
	require.Len(t, files, 2)
	require.Contains(t, string(files[0].Content), "npm install -g @anthropic-ai/claude-code")
	require.Contains(t, string(files[1].Content), "command -v claude && claude --version")
}

func TestEmbeddedDockerfileTemplate_CarriesNoHardcodedInstalls(t *testing.T) {
	for _, line := range strings.Split(string(bubbleAgentDockerfile), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		require.NotContains(t, line, "claude-code", "tool installs are preset data now, not template content")
		require.NotContains(t, line, "cursor.com/install")
		require.NotContains(t, line, "cursor-agent")
	}
}

func TestBubbleAgentDockerfile_SetsUTF8Locale(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	require.Contains(t, content, "ENV LANG=C.UTF-8")
}

func TestBubbleAgentDockerfile_WorkdirIsUnderRunUserHome(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	require.Contains(t, content, `BUBBLE_DIR="/home/$RUN_USER/bubble"`)
	require.False(t, strings.Contains(content, "/workspace"), "no remaining /workspace references should exist")
}

func TestBubbleAgentDockerfile_NoStrayRootPaths(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		require.NotContains(t, line, "/root")
	}
}

// bubble now emits the COPY lines itself, so this checks the rendered output:
// a preset's credential paths must never be baked into the image.
func TestRenderedDockerfile_NeverBakesHostCredentials(t *testing.T) {
	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cfg.Presets = []preset.Preset{claude}

	for _, content := range []string{string(bubbleAgentDockerfile), string(renderedDefault(t, cfg))} {
		for _, line := range strings.Split(content, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "COPY") || strings.HasPrefix(trimmed, "ADD") {
				require.NotContains(t, trimmed, ".claude")
				require.NotContains(t, trimmed, ".cursor")
			}
		}
	}
}

// In shared mode the image tag IS cfg.Name, and the tag becomes the staging
// directory that buildImage interpolates into `sudo mkdir -p` and, in a
// deferred cleanup, `sudo rm -rf`. config.New rejects only a separator and "..",
// so ".", the empty string, a newline and a shell metacharacter all reached that
// position. MountSetFor validates the same value at the one other place it
// becomes a path segment; buildImage applied no check at the same risk.
func TestBuildImage_RejectsAHostileSandboxNameInSharedModeBeforeTouchingTheVM(t *testing.T) {
	for _, name := range []string{
		"",                   // `sudo rm -rf /tmp/`
		".",                  // `sudo rm -rf /tmp/.`
		"bubble-a; rm -rf /", // a metacharacter in a root shell line
		"bubble-a$(id)",
		"bubble-a\nrm -rf /",
	} {
		t.Run(name, func(t *testing.T) {
			origShell, origCopy := runShellExec, runCopy
			t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })
			runShellExec = func(string, ...string) ([]byte, error) {
				t.Fatal("buildImage must reject the name before any VM round trip")
				return nil, nil
			}
			runCopy = func(string, string) ([]byte, error) {
				t.Fatal("buildImage must reject the name before staging anything")
				return nil, nil
			}

			cfg := testConfig(t)
			cfg.Name = name

			err := buildImage(SharedVMName, cfg)
			require.Error(t, err, "%q must not become a staging-directory segment", name)
			require.Contains(t, err.Error(), "bubble: error:")
		})
	}
}

// The staging directory reaches `sh -lc` as one single-quoted word, in both
// the mkdir and the deferred rm -rf.
func TestBuildImage_StagingDirIsSingleQuotedInBothShellLines(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	var shellLines []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.HasPrefix(joined, "sh -lc ") {
			shellLines = append(shellLines, joined)
		}
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) || strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return []byte("1001\n"), nil
		}
		return nil, nil
	}
	runCopy = alwaysSucceedCopy

	require.NoError(t, buildImage(testVMName, cfg))

	require.Len(t, shellLines, 2, "one mkdir line and one deferred rm -rf line: %v", shellLines)
	for _, l := range shellLines {
		require.Contains(t, l, shellSingleQuote("/tmp/bubble-agent"))
		require.NotContains(t, l, "-p /tmp/bubble-agent",
			"the path must never reach the shell unquoted")
		require.NotContains(t, l, "-rf /tmp/bubble-agent")
	}
}

// A preset script staged at os.CreateTemp's default 0600 keeps that mode all
// the way through `limactl copy` and BuildKit's `COPY`, landing root-owned and
// unreadable to the non-root run user the preset layers run as — `sh -eu
// /tmp/<script>.sh` then dies with `cannot open ...: Permission denied` (dash
// exit 2) and the image build fails on the RUN line.
func TestBuildImage_StagesBuildContextFilesReadableByRunUser(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)
	claude, err := preset.LoadBuiltin("claude-code")
	require.NoError(t, err)
	cursor, err := preset.LoadBuiltin("cursor-agent")
	require.NoError(t, err)
	cfg.Presets = []preset.Preset{claude, cursor}

	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if strings.HasSuffix(joined, "id -u "+cfg.ContainerdUser) || strings.HasSuffix(joined, "id -g "+cfg.ContainerdUser) {
			return []byte("1001\n"), nil
		}
		return nil, nil
	}

	staged := map[string]os.FileMode{}
	runCopy = func(src, dst string) ([]byte, error) {
		info, err := os.Stat(src)
		require.NoError(t, err)
		staged[dst[strings.LastIndex(dst, "/")+1:]] = info.Mode().Perm()
		return nil, nil
	}

	require.NoError(t, buildImage(testVMName, cfg))

	require.Contains(t, staged, "00-claude-code.install.sh")
	require.Contains(t, staged, "01-cursor-agent.verify.sh")
	for name, mode := range staged {
		require.NotZero(t, mode&0o044, "%s staged as %04o: the run user cannot read it", name, mode)
	}
}
