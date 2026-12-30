package network

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const unpatchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"}]}`
const patchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"},{"type":"loopback"}]}`
const legacyPrependedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"loopback"},{"type":"bridge","bridge":"br0"},{"type":"portmap"}]}`
const realNetworkNotFound = "no network found matching: bubble-foo_default\nunable to find any network matching the provided request"

func TestEnsure_CreatePathRunsInspectCreateCatCopyCp(t *testing.T) {
	vm := &fakeVM{}

	var order []string
	vm.run = func(args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte(realNetworkNotFound), fakeExitError(1)
		case strings.Contains(joined, "ip link delete"):
			order = append(order, "link-delete")
			return []byte(`Cannot find device "br-e0c60b2b9a71"`), fakeExitError(1)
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
	vm.copy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	require.NoError(t, Ensure(vm, "bubble-foo_default"))
	require.Equal(t, []string{"inspect", "link-delete", "create", "cat", "copy", "cp"}, order,
		"explicit --network must reach network create on nerdctl 2.3.4's real not-found wording, "+
			"and must first clear any orphaned bridge link left by a previous teardown")
}

func TestEnsure_CreatePathDeletesTheDerivedOrphanBridgeBeforeCreating(t *testing.T) {
	vm := &fakeVM{}

	var linkArgs []string
	var deletedBeforeCreate bool
	var linkDeleted bool
	vm.run = func(args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			return []byte(realNetworkNotFound), fakeExitError(1)
		case strings.Contains(joined, "ip link delete"):
			linkArgs = args
			linkDeleted = true
			return nil, nil
		case strings.Contains(joined, "network create"):
			deletedBeforeCreate = linkDeleted
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		default:
			return nil, nil
		}
	}
	vm.copy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, Ensure(vm, "bubble-foo_default"))
	require.True(t, linkDeleted, "the create path must clear an orphaned bridge link")
	require.True(t, deletedBeforeCreate,
		"the orphaned link must be deleted BEFORE network create — otherwise nerdctl counts the live "+
			"stale bridge's subnet as used, allocates a different /24, and the CNI bridge ADD then fails")
	require.Equal(t,
		[]string{"sudo", "ip", "link", "delete", BridgeFor("bubble-foo_default")}, linkArgs,
		"only the bridge derived from THIS network's name may be deleted")
}

func TestEnsure_ExistingNetworkNeverDeletesTheBridge(t *testing.T) {
	vm := &fakeVM{}

	vm.run = func(args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			return []byte("[{}]"), nil
		case strings.Contains(joined, "ip link delete"):
			t.Fatalf("a live network's bridge must never be deleted: %v", args)
			return nil, nil
		case strings.Contains(joined, "sudo cat"):
			return []byte(patchedConflist), nil
		default:
			return nil, nil
		}
	}
	vm.copy = func(src, dst string) ([]byte, error) { return nil, nil }

	require.NoError(t, Ensure(vm, "bubble-foo_default"))
}

func TestRemoveOrphanedBridge_Classification(t *testing.T) {
	t.Run("missing link is not an error", func(t *testing.T) {
		vm := &fakeVM{}
		vm.run = func(args ...string) ([]byte, error) {
			return []byte(`Cannot find device "br-e0c60b2b9a71"`), fakeExitError(1)
		}
		require.NoError(t, removeOrphanedBridge(vm, "bubble-foo_default"),
			"an absent bridge is the healthy case and must not fail the up")
	})

	t.Run("real failure propagates", func(t *testing.T) {
		vm := &fakeVM{}
		vm.run = func(args ...string) ([]byte, error) {
			return []byte("RTNETLINK answers: Operation not permitted"), fakeExitError(1)
		}
		err := removeOrphanedBridge(vm, "bubble-foo_default")
		require.Error(t, err)
		require.Contains(t, err.Error(), "Failed to remove orphaned network bridge")
	})

	t.Run("nerdctl's shared default bridge is never touched", func(t *testing.T) {
		vm := &fakeVM{}
		vm.run = func(args ...string) ([]byte, error) {
			t.Fatalf("nerdctl0 backs every sibling stack and must never be deleted: %v", args)
			return nil, nil
		}
		require.NoError(t, removeOrphanedBridge(vm, nerdctlDefaultNetworkName))
	})
}

func TestEnsure_ExistingAlreadyPatchedIsNoOpWrite(t *testing.T) {
	vm := &fakeVM{}

	var order []string
	vm.run = func(args ...string) ([]byte, error) {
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
	vm.copy = func(src, dst string) ([]byte, error) {
		order = append(order, "copy")
		return nil, nil
	}

	require.NoError(t, Ensure(vm, "bubble-foo_default"))
	require.Equal(t, []string{"inspect", "cat"}, order,
		"an existing already-patched network must never re-create nor write the conflist")
	require.NotContains(t, order, "copy")
	require.NotContains(t, order, "cp")
}

func TestComposeNetwork_ReproducesSpikeProofD(t *testing.T) {
	require.Equal(t, "bubble-foo-0123456789abcdef_default", ComposeNetwork("bubble-foo-0123456789abcdef"),
		"ComposeNetwork must reproduce nerdctl's <project>_default byte-for-byte (10-SPIKE-FINDINGS Proof d)")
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

func TestPatchLoopbackConflist_AppendsSoBridgeKeepsPluginsZero(t *testing.T) {
	in := []byte(`{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge","bridge":"br0"},{"type":"portmap"}]}`)

	out, changed, err := patchLoopbackConflist(in)
	require.NoError(t, err)
	require.True(t, changed)

	require.Equal(t, []string{"bridge", "portmap", "loopback"}, pluginTypes(t, out),
		"loopback must be APPENDED: nerdctl reads the bridge interface name from plugins[0] only "+
			"(netutil_unix.go clean()/subnets()), so a leading loopback makes `nerdctl network rm` "+
			"skip bridge teardown and leak the br-<id> link")

	var top map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &top))
	require.JSONEq(t, `"1.0.0"`, string(top["cniVersion"]), "cniVersion must survive the patch")
	require.JSONEq(t, `"bubble-foo_default"`, string(top["name"]), "name must survive the patch")

	var plugins []json.RawMessage
	require.NoError(t, json.Unmarshal(top["plugins"], &plugins))
	var bridge map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plugins[0], &bridge))
	require.JSONEq(t, `"br0"`, string(bridge["bridge"]), "inner bridge plugin bytes must survive the round-trip")
}

func TestPatchLoopbackConflist_MigratesLegacyLeadingLoopbackToLast(t *testing.T) {
	out, changed, err := patchLoopbackConflist([]byte(legacyPrependedConflist))
	require.NoError(t, err)
	require.True(t, changed,
		"a conflist patched by the old prepending build must be migrated, not left alone — "+
			"leaving loopback at plugins[0] keeps leaking the bridge on every compose down")
	require.Equal(t, []string{"bridge", "portmap", "loopback"}, pluginTypes(t, out),
		"migration must move the existing loopback entry to the end and keep the bridge at plugins[0]")

	var top map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &top))
	var plugins []json.RawMessage
	require.NoError(t, json.Unmarshal(top["plugins"], &plugins))
	var bridge map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plugins[0], &bridge))
	require.JSONEq(t, `"br0"`, string(bridge["bridge"]), "migration must not drop the bridge plugin's own fields")

	again, changedAgain, err := patchLoopbackConflist(out)
	require.NoError(t, err)
	require.False(t, changedAgain, "migration must converge after one pass")
	require.Equal(t, out, again)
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

func TestPatchLoopbackConflist_AlreadyTrailingLoopbackReturnedUnchanged(t *testing.T) {
	in := []byte(`{"cniVersion":"1.0.0","name":"x","plugins":[{"type":"bridge"},{"type":"loopback"}]}`)

	out, changed, err := patchLoopbackConflist(in)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, in, out, "a conflist already carrying a trailing loopback must be returned byte-identical")
}

func TestPatchLoopbackConflist_LoopbackOnlyConflistConverges(t *testing.T) {
	in := []byte(`{"cniVersion":"1.0.0","name":"x","plugins":[{"type":"loopback"}]}`)

	out, changed, err := patchLoopbackConflist(in)
	require.NoError(t, err)
	require.False(t, changed,
		"a single-plugin loopback conflist has nothing to reorder — reporting it as changed would rewrite it forever")
	require.Equal(t, in, out)
}

func TestBridgeFor_ReproducesNerdctlDerivation(t *testing.T) {
	require.Equal(t, "br-dc2028d39c31", BridgeFor("bubble-property-agent-be30f96341c62098_default"),
		"must reproduce nerdctl's `br-`+hex(sha256(name))[:12] (netutil_unix.go:129 + netutil.go networkID); "+
			"this exact value is the bridge leaked in the reported compose-down-cni-bridge-leak failure")

	require.Equal(t, nerdctlDefaultBridgeInterface, BridgeFor(nerdctlDefaultNetworkName),
		"nerdctl names the default network's bridge nerdctl0, not br-<hash>")

	require.Equal(t, BridgeFor("bubble-foo_default"), BridgeFor("bubble-foo_default"),
		"the derivation must be deterministic — that stability is exactly why a leaked link collides on recreate")
	require.NotEqual(t, BridgeFor("bubble-foo_default"), BridgeFor("bubble-bar_default"))
	require.Len(t, BridgeFor("bubble-foo_default"), len("br-")+12)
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
			got := ComposeProject(in)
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
			require.Equal(t, "bubble", ComposeProject(in),
				"empty/junk input must fall back to \"bubble\", never a bare _default or leading separator")
		})
	}
}

func TestComposeProjectName_Deterministic(t *testing.T) {
	require.Equal(t, ComposeProject("bubble-foo-0123456789abcdef"), ComposeProject("bubble-foo-0123456789abcdef"))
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

func TestRemove_IssuesRmAndConflistCleanup(t *testing.T) {
	vm := &fakeVM{}

	var order []string
	vm.run = func(args ...string) ([]byte, error) {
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

	require.NoError(t, Remove(vm, "bubble-foo_default"))
	require.Equal(t, []string{"rm", "rm-conflist"}, order,
		"Remove must issue both network rm and the conflist rm -f (Pitfall-5)")
}

func TestRemove_NotFoundNetworkReturnsNil(t *testing.T) {
	vm := &fakeVM{}

	var conflistRemoved bool
	vm.run = func(args ...string) ([]byte, error) {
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

	require.NoError(t, Remove(vm, "bubble-foo_default"),
		"a not-found network rm must be treated as success (idempotent)")
	require.True(t, conflistRemoved, "the conflist must still be cleaned up even when the network was already gone")
}

func TestRemove_RealRmErrorPropagates(t *testing.T) {
	vm := &fakeVM{}

	vm.run = func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "network rm") {
			return []byte("permission denied"), fakeExitError(1)
		}
		return nil, nil
	}

	err := Remove(vm, "bubble-foo_default")
	require.Error(t, err)
	require.Contains(t, err.Error(), "Failed to remove network")
}

func TestExists_Classification(t *testing.T) {
	t.Run("exists", func(t *testing.T) {
		vm := &fakeVM{}
		vm.run = func(args ...string) ([]byte, error) { return []byte("[{}]"), nil }

		exists, err := Exists(vm, "bubble-foo_default")
		require.NoError(t, err)
		require.True(t, exists)
	})

	t.Run("not found maps to false,nil", func(t *testing.T) {
		vm := &fakeVM{}
		vm.run = func(args ...string) ([]byte, error) {
			return []byte(realNetworkNotFound), fakeExitError(1)
		}

		exists, err := Exists(vm, "bubble-foo_default")
		require.NoError(t, err, "auto-join must treat nerdctl 2.3.4's real not-found wording as absent")
		require.False(t, exists)
	})

	t.Run("unclassified error propagates", func(t *testing.T) {
		vm := &fakeVM{}
		vm.run = func(args ...string) ([]byte, error) {
			return []byte("permission denied"), fakeExitError(1)
		}

		exists, err := Exists(vm, "bubble-foo_default")
		require.Error(t, err)
		require.False(t, exists)
	})
}
