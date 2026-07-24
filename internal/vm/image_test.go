package vm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func testConfig(t *testing.T) config.Config {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	cfg, err := config.New("bubble-testimg-0000000000000000")
	require.NoError(t, err)
	return cfg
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
		case strings.Contains(joined, "mkdir -p /tmp/bubble-agent"):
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
	require.Equal(t, bubbleAgentDockerfile, copiedFileContents, "staged file must be byte-identical to the embedded Dockerfile")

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
	expectedHash := imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))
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
		case strings.Contains(joined, "rm -rf /tmp/bubble-agent"):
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
	expectedHash := imageSourceHash(custom, cfg.ContainerdUser, extractBaseImageRef(custom))
	require.Equal(t, expectedHash, strings.SplitN(string(markerContents), "\n", 2)[0])
}

func TestBuildImage_ProbeFailureAbortsWithChecklist(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	cfg := testConfig(t)

	idCalled := false
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "mkdir -p /tmp/bubble-agent"):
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
		if strings.Contains(joined, "mkdir -p /tmp/bubble-agent") {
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
		if strings.Contains(joined, "mkdir -p /tmp/bubble-agent") {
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

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.False(t, current)
}

func TestImageMarkerIsCurrent_OldFormatTimestampOnlyIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte("2026-07-18T10:00:00Z\n"), 0o644))

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.False(t, current)
}

func TestImageMarkerIsCurrent_MatchingHashIsCurrent(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	hash := imageSourceHash(bubbleAgentDockerfile, cfg.ContainerdUser, extractBaseImageRef(bubbleAgentDockerfile))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(hash+"\nsome-timestamp\n"), 0o644))

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.True(t, current)
}

func TestImageMarkerIsCurrent_LegacyVersionMarkerIsStale(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfg.ImageBuiltMarkerPath()), 0o755))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(imageMarkerVersion+"\nsome-timestamp\n"), 0o644))

	current, err := imageMarkerIsCurrent(cfg)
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

	hashA := imageSourceHash(custom, cfgA.ContainerdUser, extractBaseImageRef(custom))
	require.NoError(t, os.WriteFile(cfg.ImageBuiltMarkerPath(), []byte(hashA+"\nts\n"), 0o644))

	current, err := imageMarkerIsCurrent(cfg)
	require.NoError(t, err)
	require.False(t, current)

	currentA, err := imageMarkerIsCurrent(cfgA)
	require.NoError(t, err)
	require.True(t, currentA)
}

func TestImageMarkerIsCurrent_ReadErrorPropagates(t *testing.T) {
	cfg := testConfig(t)
	require.NoError(t, os.MkdirAll(cfg.ImageBuiltMarkerPath(), 0o755))

	_, err := imageMarkerIsCurrent(cfg)
	require.Error(t, err)
}

func TestResolveDockerfileBytes(t *testing.T) {
	cfg := testConfig(t)

	embedded, err := resolveDockerfileBytes(cfg)
	require.NoError(t, err)
	require.Equal(t, bubbleAgentDockerfile, embedded)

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
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, extractBaseImageRef([]byte(tc.in)))
		})
	}
}

func TestImageSourceHash(t *testing.T) {
	base := imageSourceHash([]byte("FROM a\n"), "wanderer", "a")
	require.NotEmpty(t, base)
	require.Equal(t, base, imageSourceHash([]byte("FROM a\n"), "wanderer", "a"))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM b\n"), "wanderer", "a"))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM a\n"), "other", "a"))
	require.NotEqual(t, base, imageSourceHash([]byte("FROM a\n"), "wanderer", "b"))
}

func TestBubbleAgentDockerfile_InstallsClaudeCodeCLI(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	require.Contains(t, content, "npm install -g @anthropic-ai/claude-code")
	require.Contains(t, content, "claude --version")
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

func TestBubbleAgentDockerfile_NeverBakesHostCredentials(t *testing.T) {
	content := string(bubbleAgentDockerfile)
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "COPY") || strings.HasPrefix(trimmed, "ADD") {
			require.NotContains(t, trimmed, ".claude")
			require.NotContains(t, trimmed, ".cursor")
		}
	}
}
