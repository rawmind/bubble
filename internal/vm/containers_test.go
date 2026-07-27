package vm

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func withShellExecStub(t *testing.T, out []byte, err error) {
	t.Helper()

	orig := runShellExec
	t.Cleanup(func() {
		runShellExec = orig
	})
	runShellExec = func(string, ...string) ([]byte, error) {
		return out, err
	}
}

func findRow(rows []ContainerRow, name string) (ContainerRow, bool) {
	for _, r := range rows {
		if r.Name == name {
			return r, true
		}
	}
	return ContainerRow{}, false
}

func TestListBubbleContainers_GroupsAndFilters(t *testing.T) {
	svc := `{"Names":"bubble-x-abc123-redis-1","Image":"redis:7","Status":"Up (healthy)","Ports":"0.0.0.0:6379->6379/tcp","Labels":"com.docker.compose.project=bubble-x-abc123,com.docker.compose.service=redis"}`
	session := `{"Names":"bubble-session-zzz","Image":"debian:bookworm-slim","Status":"Up","Ports":"","Labels":"bubble.session=bubble-x-abc123"}`
	other := `{"Names":"integration-test-mongo","Image":"mongo:7","Status":"Up","Ports":"0.0.0.0:27017->27017/tcp","Labels":"foo=bar"}`

	withShellExecStub(t, []byte(svc+"\n"+session+"\n"+other+"\n"), nil)

	rows, err := ListBubbleContainers("bubble-shared")
	require.NoError(t, err)
	require.Len(t, rows, 2, "the non-bubble container must be excluded")

	svcRow, ok := findRow(rows, "bubble-x-abc123-redis-1")
	require.True(t, ok, "the compose service row must be present")
	require.Equal(t, "bubble-x-abc123", svcRow.Project)
	require.Equal(t, "redis", svcRow.Service)
	require.Empty(t, svcRow.Session)
	require.Equal(t, "redis:7", svcRow.Image)
	require.Equal(t, "Up (healthy)", svcRow.Status)
	require.Equal(t, "0.0.0.0:6379->6379/tcp", svcRow.Ports)

	sessRow, ok := findRow(rows, "bubble-session-zzz")
	require.True(t, ok, "the session container row must be present")
	require.Equal(t, "bubble-x-abc123", sessRow.Session)
	require.Empty(t, sessRow.Project)

	_, leaked := findRow(rows, "integration-test-mongo")
	require.False(t, leaked, "a non-bubble container must never leak into the tree")
}

func TestListBubbleContainers_MalformedRowSkipped(t *testing.T) {
	good := `{"Names":"bubble-x-abc123-api-1","Image":"api:latest","Status":"Up","Ports":"","Labels":"com.docker.compose.project=bubble-x-abc123,com.docker.compose.service=api"}`
	malformed := `{not valid json`

	withShellExecStub(t, []byte(malformed+"\n"+good+"\n"), nil)

	rows, err := ListBubbleContainers("bubble-shared")
	require.NoError(t, err, "a malformed row must never abort the listing")
	require.Len(t, rows, 1, "only the well-formed bubble row survives")
	require.Equal(t, "api", rows[0].Service)
}

func TestListBubbleContainers_SessionSurfaced(t *testing.T) {
	session := `{"Names":"bubble-session-only","Image":"debian:bookworm-slim","Status":"Up","Ports":"","Labels":"bubble.session=bubble-solo-def456"}`

	withShellExecStub(t, []byte(session+"\n"), nil)

	rows, err := ListBubbleContainers("bubble-solo-def456")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "bubble-solo-def456", rows[0].Session)
	require.Equal(t, "bubble-session-only", rows[0].Name)
	require.Empty(t, rows[0].Project, "a session container has no compose project")
}
