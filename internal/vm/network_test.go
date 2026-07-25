package vm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

const unpatchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"}]}`
const patchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"loopback"},{"type":"bridge"},{"type":"portmap"}]}`
const realNetworkNotFound = "no network found matching: bubble-foo_default\nunable to find any network matching the provided request"

func TestEnsureNetwork_CreatePathRunsInspectCreateCatCopyCp(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte(realNetworkNotFound), fakeExitError(1)
		case strings.Contains(joined, "network create"):
			order = append(order, "create")
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			order = append(order, "cat")
			return []byte(unpatchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			order = append(order, "cp")
			return nil, nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	require.NoError(t, EnsureNetwork("bubble-foo-0000000000000000", config.Config{}, "bubble-foo_default"))
	require.Equal(t, []string{"inspect", "create", "cat", "copy", "cp"}, order,
		"D-01 explicit --network must reach network create on nerdctl 2.3.4's real not-found wording")
}

func TestEnsureNetwork_ExistingAlreadyPatchedIsNoOpWrite(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte("[{}]"), nil
		case strings.Contains(joined, "network create"):
			order = append(order, "create")
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			order = append(order, "cat")
			return []byte(patchedConflist), nil
		case strings.Contains(joined, "sudo cp"):
			order = append(order, "cp")
			return nil, nil
		default:
			return nil, nil
		}
	}
	runCopy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	require.NoError(t, EnsureNetwork("bubble-foo-0000000000000000", config.Config{}, "bubble-foo_default"))
	require.Equal(t, []string{"inspect", "cat"}, order,
		"an existing already-patched network must never re-create nor write the conflist")
	require.NotContains(t, order, "copy")
	require.NotContains(t, order, "cp")
}

func TestNetworkNameFor_ReproducesSpikeProofD(t *testing.T) {
	require.Equal(t, "bubble-foo-0123456789abcdef_default", networkNameFor("bubble-foo-0123456789abcdef"),
		"networkNameFor must reproduce nerdctl's <project>_default byte-for-byte (10-SPIKE-FINDINGS Proof d)")
}

func TestProjectNetworkName_ReproducesDerivedName(t *testing.T) {
	require.Equal(t, "bubble-foo-0123456789abcdef_default", ProjectNetworkName("bubble-foo-0123456789abcdef"),
		"the exported wrapper must return the same derived name as networkNameFor (10-SPIKE-FINDINGS Proof d)")
	require.Equal(t, networkNameFor("bubble-foo-0123456789abcdef"), ProjectNetworkName("bubble-foo-0123456789abcdef"))
}

func pluginTypes(t *testing.T, conflist []byte) []string {
	t.Helper()
	var top map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(conflist, &top))
	var plugins []json.RawMessage
	require.NoError(t, json.Unmarshal(top["plugins"], &plugins))
	var types []string
	for _, plugin := range plugins {
		var typed struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal(plugin, &typed))
		types = append(types, typed.Type)
	}
	return types
}

func TestPatchLoopbackConflist_PrependsPreservesKeysAndPluginOrder(t *testing.T) {
	in := []byte(`{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge","bridge":"br0"},{"type":"portmap"}]}`)

	out, changed, err := patchLoopbackConflist(in)
	require.NoError(t, err)
	require.True(t, changed)

	require.Equal(t, []string{"loopback", "bridge", "portmap"}, pluginTypes(t, out),
		"loopback must be prepended, existing plugin order preserved")

	var top map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &top))
	require.JSONEq(t, `"1.0.0"`, string(top["cniVersion"]), "cniVersion must survive the patch")
	require.JSONEq(t, `"bubble-foo_default"`, string(top["name"]), "name must survive the patch")

	var bridge map[string]json.RawMessage
	types := pluginTypes(t, out)
	require.Equal(t, "loopback", types[0])
	var plugins []json.RawMessage
	require.NoError(t, json.Unmarshal(top["plugins"], &plugins))
	require.NoError(t, json.Unmarshal(plugins[1], &bridge))
	require.JSONEq(t, `"br0"`, string(bridge["bridge"]), "inner bridge plugin bytes must survive the round-trip")
}

func TestPatchLoopbackConflist_IdempotentByteIdenticalOnSecondCall(t *testing.T) {
	in := []byte(`{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"}]}`)

	first, changed1, err := patchLoopbackConflist(in)
	require.NoError(t, err)
	require.True(t, changed1)

	second, changed2, err := patchLoopbackConflist(first)
	require.NoError(t, err)
	require.False(t, changed2, "second patch must be a no-op")
	require.Equal(t, first, second, "second call must return byte-identical output")
}

func TestPatchLoopbackConflist_AlreadyLoopbackReturnedUnchanged(t *testing.T) {
	in := []byte(`{"cniVersion":"1.0.0","name":"x","plugins":[{"type":"loopback"},{"type":"bridge"}]}`)

	out, changed, err := patchLoopbackConflist(in)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, in, out, "an already-loopback conflist must be returned byte-identical")
}

func TestComposeProjectName_AdversarialContainsNoShellMetacharactersOrTraversal(t *testing.T) {
	adversarial := []string{
		"; rm -rf /",
		"$(whoami)",
		"`whoami`",
		"a|b",
		"a && b",
		"../evil",
		"/etc/passwd",
	}
	disallowed := []string{";", "$", "(", ")", "`", "|", "&", "/", ".", " "}

	for _, in := range adversarial {
		t.Run(in, func(t *testing.T) {
			got := composeProjectNameFor(in)
			require.NotContains(t, got, "..", "output must never contain a path-traversal token")
			for _, ch := range disallowed {
				require.NotContains(t, got, ch, "output must never contain %q", ch)
			}
			require.Regexp(t, `^[a-z0-9_-]+$`, got, "output must stay within compose's charset")
		})
	}
}

func TestComposeProjectName_EmptyAndJunkFallBackToBubble(t *testing.T) {
	cases := []string{"", "!!!", "///", "---", "___", "-_-", "  "}
	for _, in := range cases {
		t.Run(in, func(t *testing.T) {
			require.Equal(t, "bubble", composeProjectNameFor(in),
				"empty/junk input must fall back to \"bubble\", never a bare _default or leading separator")
		})
	}
}

func TestComposeProjectName_Deterministic(t *testing.T) {
	require.Equal(t, composeProjectNameFor("bubble-foo-0123456789abcdef"), composeProjectNameFor("bubble-foo-0123456789abcdef"))
}

func TestConflistPath_RejectsTraversalBeforeBuildingPath(t *testing.T) {
	invalid := []string{"../evil", "/etc/passwd", "foo/bar", "foo bar", "foo;bar", "Foo", ""}
	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			path, err := conflistPathFor(name)
			require.Error(t, err, "a name failing ^[a-z0-9_-]+$ must be rejected")
			require.Empty(t, path, "no path may be built for a rejected name")
		})
	}
}

func TestConflistPath_ValidNameYieldsNamespacedPath(t *testing.T) {
	path, err := conflistPathFor("bubble-foo_default")
	require.NoError(t, err)
	require.Equal(t, "/etc/cni/net.d/default/nerdctl-bubble-foo_default.conflist", path,
		"user-created conflists live in the namespaced default/ subdir (10-SPIKE-FINDINGS Proof a)")
}

func TestRemoveNetwork_IssuesRmAndConflistCleanup(t *testing.T) {
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network rm"):
			order = append(order, "rm")
			return nil, nil
		case strings.Contains(joined, "rm -f"):
			order = append(order, "rm-conflist")
			return nil, nil
		default:
			return nil, nil
		}
	}

	require.NoError(t, RemoveNetwork("bubble-foo-0000000000000000", "bubble-foo_default"))
	require.Equal(t, []string{"rm", "rm-conflist"}, order,
		"RemoveNetwork must issue both network rm and the conflist rm -f (Pitfall-5)")
}

func TestRemoveNetwork_NotFoundNetworkReturnsNil(t *testing.T) {
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	var conflistRemoved bool
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network rm"):
			return []byte(realNetworkNotFound), fakeExitError(1)
		case strings.Contains(joined, "rm -f"):
			conflistRemoved = true
			return nil, nil
		default:
			return nil, nil
		}
	}

	require.NoError(t, RemoveNetwork("bubble-foo-0000000000000000", "bubble-foo_default"),
		"a not-found network rm must be treated as success (idempotent)")
	require.True(t, conflistRemoved, "the conflist must still be cleaned up even when the network was already gone")
}

func TestRemoveNetwork_RealRmErrorPropagates(t *testing.T) {
	origShell := runShellExec
	t.Cleanup(func() { runShellExec = origShell })

	runShellExec = func(name string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "network rm") {
			return []byte("permission denied"), fakeExitError(1)
		}
		return nil, nil
	}

	err := RemoveNetwork("bubble-foo-0000000000000000", "bubble-foo_default")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to remove network")
}

func TestNetworkExists_Classification(t *testing.T) {
	t.Run("exists", func(t *testing.T) {
		origShell := runShellExec
		t.Cleanup(func() { runShellExec = origShell })
		runShellExec = func(name string, args ...string) ([]byte, error) { return []byte("[{}]"), nil }

		exists, err := NetworkExists("bubble-foo-0000000000000000", "bubble-foo_default")
		require.NoError(t, err)
		require.True(t, exists)
	})

	t.Run("not found maps to false,nil", func(t *testing.T) {
		origShell := runShellExec
		t.Cleanup(func() { runShellExec = origShell })
		runShellExec = func(name string, args ...string) ([]byte, error) {
			return []byte(realNetworkNotFound), fakeExitError(1)
		}

		exists, err := NetworkExists("bubble-foo-0000000000000000", "bubble-foo_default")
		require.NoError(t, err, "D-02 auto-join must treat nerdctl 2.3.4's real not-found wording as absent")
		require.False(t, exists)
	})

	t.Run("unclassified error propagates", func(t *testing.T) {
		origShell := runShellExec
		t.Cleanup(func() { runShellExec = origShell })
		runShellExec = func(name string, args ...string) ([]byte, error) {
			return []byte("permission denied"), fakeExitError(1)
		}

		exists, err := NetworkExists("bubble-foo-0000000000000000", "bubble-foo_default")
		require.Error(t, err)
		require.False(t, exists)
	})
}
