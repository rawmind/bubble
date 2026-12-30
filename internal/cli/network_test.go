package cli

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
	"bubble/internal/network"
	"bubble/internal/vm"
)

var sampleNetworkLog = network.Log{Requests: []network.Request{
	{Time: time.Unix(1, 0), Result: network.Allowed, Site: "github.com", Port: "443", Ended: true, Sent: 301777, Received: 80},
	{Time: time.Unix(2, 0), Result: network.Blocked, Site: "evil\x1b[31m\t.example", Port: "443", AskedFor: "github.com", Ended: true},
	{Time: time.Unix(3, 0), Result: network.Allowed, Site: "claude.ai", Port: "443"},
	{Time: time.Unix(4, 0), Result: network.Failed, Ended: true},
}}

func TestPrintNetworkLog(t *testing.T) {
	var out, notes bytes.Buffer
	require.NoError(t, printNetworkLog(&out, &notes, sampleNetworkLog, false, 0))
	require.Regexp(t, `allowed +294\.7 KiB +80 B +github\.com:443\n`, out.String())
	require.Regexp(t, `blocked +0 B +0 B +evil \.example:443 \(through github\.com\)\n`, out.String())
	require.Regexp(t, `allowed +- +- +claude\.ai:443\n`, out.String())
	require.Contains(t, out.String(), "(unreadable request)")
	require.NotContains(t, out.String(), "\x1b")
	require.Empty(t, notes.String())
}

func TestPrintNetworkLogFilters(t *testing.T) {
	var out, notes bytes.Buffer
	require.NoError(t, printNetworkLog(&out, &notes, sampleNetworkLog, true, 0))
	require.NotContains(t, out.String(), "allowed")
	require.Contains(t, out.String(), "blocked")

	out.Reset()
	require.NoError(t, printNetworkLog(&out, &notes, sampleNetworkLog, false, 1))
	require.NotContains(t, out.String(), "github.com")
	require.Contains(t, notes.String(), "latest 1 of 4")
}

func TestPrintNetworkLogSaysWhatIsMissing(t *testing.T) {
	var out, notes bytes.Buffer
	require.NoError(t, printNetworkLog(&out, &notes, network.Log{Unreadable: 2, Truncated: true}, false, 0))
	require.Empty(t, out.String())
	require.Contains(t, notes.String(), "2 line(s)")
	require.Contains(t, notes.String(), "oldest entries are not shown")
	require.Contains(t, notes.String(), "only sessions of a workspace with allow:")
}

func TestNetworkLogNeverStartsAVM(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	stubVar(t, &checkPreflight, func() error { return nil })
	stubVar(t, &inspectVM, func(string) (vm.Instance, error) { return vm.Instance{State: "stopped"}, nil })
	stubVar(t, &readNetworkLog, func(string, config.Config) (network.Log, error) {
		t.Fatal("read the log of a stopped VM")
		return network.Log{}, nil
	})
	err := networkLogCmd.RunE(networkLogCmd, nil)
	require.ErrorContains(t, err, "not running (state: stopped)")
}
