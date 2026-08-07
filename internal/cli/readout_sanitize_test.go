package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/vm"
)

// sanitizeInline was introduced for the Presets cell because "a tab in a
// tabwriter cell shifts columns and could forge a status row" (T-19-16), but
// the compose rows four lines above it kept sanitizeField — which is
// sanitizeConsole and explicitly PRESERVES \t and \n. A compose service name
// comes from the project's own docker-compose.yml, so the same hostile value
// reached the same tabwriter through the neighbouring call.
func TestStatus_ComposeRowsCannotForgeAReadoutRow(t *testing.T) {
	proj := currentComposeProject(t)

	stubStatusCompose(t, "running",
		func(string) ([]vm.ContainerRow, error) {
			return []vm.ContainerRow{
				{Project: proj, Service: "redis\nMode:\tforged", Name: "n1", Image: "redis:7", Status: "Up\tInjected:\tvalue"},
			}, nil
		},
		func(string, string) (bool, error) { return false, nil },
	)

	lines := statusLines(t)

	require.Equal(t, 1, countPrefixed(lines, "Mode:"),
		"a compose service name must not forge a second Mode: row")
	for _, l := range lines {
		require.False(t, strings.HasPrefix(strings.TrimSpace(l), "Injected:"),
			"a compose status must not forge a readout row: %q", l)
	}
	require.Contains(t, strings.Join(lines, "\n"), "redis")
}

// The same for `bubble ls`, whose every cell had the same call.
//
// This test used to call sanitizeInline and sanitizeField directly and assert
// their return values, which are properties of the two helpers and not of the
// nine `ls.go` call sites. It passed with `ls.go` fully regressed to
// sanitizeField. It now drives the real command, the way its sibling above
// drives the real status readout.
//
// Every one of the nine cells carries a hostile value: the fleet row's name,
// mode, state and sizing, the compose-project heading, and a child row's label,
// image, status and ports. The load-bearing assertion is the LINE COUNT — a
// newline that survives into a cell is exactly one extra line — plus the absence
// of any forged label at the start of a line.
func TestLs_CellsCannotForgeARow(t *testing.T) {
	stubLs(t,
		func() ([]vm.FleetVM, error) {
			return []vm.FleetVM{
				// State must be exactly "running" or ls skips the container tree,
				// so the hostile state goes on a second, stopped VM.
				{Name: "bubble-a\nMode:\tforged-vm", Mode: "shared\nInjected:\tmode", State: "running", CPUs: "4", Memory: "8 GiB\nInjected:\tsizing"},
				{Name: "bubble-b", Mode: "per-project", State: "stopped\r\nInjected:\tstate", CPUs: "2", Memory: "4 GiB"},
			}, nil
		},
		func(string) ([]vm.ContainerRow, error) {
			return []vm.ContainerRow{{
				Project: "proj\nInjected:\tproject",
				Service: "redis\tshifted\nInjected:\tservice",
				Name:    "bubble-a-redis-1",
				Image:   "redis:7\nInjected:\timage",
				Status:  "Up\nInjected:\tstatus",
				Ports:   "6379/tcp\nInjected:\tports",
			}}, nil
		},
	)

	out, err := execRoot(t, []string{"ls"})
	require.NoError(t, err)

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	require.Len(t, lines, 4,
		"two fleet rows + one project heading + one child row; any extra line is a cell that forged one:\n%s", out)

	for _, l := range lines {
		require.False(t, strings.HasPrefix(strings.TrimSpace(l), "Injected:"),
			"no cell may start a readout row: %q", l)
		require.False(t, strings.HasPrefix(strings.TrimSpace(l), "Mode:"),
			"no cell may forge a fleet row: %q", l)
		require.NotContains(t, l, "\r")
	}

	// The values still render — flattened, not dropped. Without this the line
	// count could be satisfied by sanitizing everything away.
	require.Contains(t, out, "bubble-a Mode: forged-vm")
	require.Contains(t, out, "redis shifted")

	// Why sanitizeField is the wrong function for a cell. This is a property of
	// the helper, not of the call sites — the assertions above are what cover
	// those.
	require.Contains(t, sanitizeField("a\tb\nc"), "\t")
	require.Contains(t, sanitizeField("a\tb\nc"), "\n")
	require.Equal(t, "a b c", sanitizeInline("a\tb\nc"))
}

// sanitizeInline used to map '\r' to a space as well, but sanitizeConsole —
// which sanitizeField runs first — already drops it, since 0x0D is below 0x20
// and is neither '\n' nor '\t'. The branch could never fire, so the "x\r\ny"
// case in the ls test passed for a different reason than the one it stated.
//
// Dropping a byte and replacing it with a space are DIFFERENT outcomes, so this
// pins which one is the contract: \r vanishes, it does not become a space.
func TestSanitizeInline_CarriageReturnIsDroppedNotSpaced(t *testing.T) {
	require.Equal(t, "", sanitizeField("\r"),
		"sanitizeConsole owns \\r and drops it — that is why sanitizeInline needs no case for it")
	require.Equal(t, "xy", sanitizeInline("x\ry"))
	require.Equal(t, "x y", sanitizeInline("x\ny"), "\\n by contrast becomes a space")
	require.Equal(t, "x y", sanitizeInline("x\ty"))
	require.Equal(t, "x y", sanitizeInline("x\r\ny"),
		"one space from the \\n, none from the dropped \\r")
}
