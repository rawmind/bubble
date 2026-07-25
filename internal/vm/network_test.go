package vm

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

const unpatchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"bridge"},{"type":"portmap"}]}`
const patchedConflist = `{"cniVersion":"1.0.0","name":"bubble-foo_default","plugins":[{"type":"loopback"},{"type":"bridge"},{"type":"portmap"}]}`

func TestEnsureNetwork_CreatePathRunsInspectCreateCatCopyCp(t *testing.T) {
	origShell, origCopy := runShellExec, runCopy
	t.Cleanup(func() { runShellExec, runCopy = origShell, origCopy })

	var order []string
	runShellExec = func(name string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "network inspect"):
			order = append(order, "inspect")
			return []byte("no such object"), fakeExitError(1)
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
		"the loopback patch (cat->copy->cp) must land AFTER network create")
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
