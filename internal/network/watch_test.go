package network

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

func TestWatchedConnectionsAreInTheLog(t *testing.T) {
	log := parseLog([]byte(`bubble-seen 100.000 open 10.4.7.2:5000 tcp github.com 140.82.112.3 443 0 0
bubble-seen 101.000 open 10.4.7.2:5001 tcp - 140.82.112.4 22 0 0
bubble-seen 102.000 open 10.4.7.2:5002 udp - 1.1.1.1 443 0 0
bubble-seen 100.000 end 10.4.7.2:5000 tcp github.com 140.82.112.3 443 5000 7000
bubble-seen 103.000 end 10.4.7.2:5003 tcp example.com 1.2.3.4 80 5 6
bubble-seen 104.000 fail 10.4.7.2:5004 tcp - 1.2.3.4 81 0 0
bubble-seen lost 105.000
bubble-seen nonsense
`))
	for i := range log.Requests {
		require.Equal(t, int64(100+i), log.Requests[i].Time.Unix())
		log.Requests[i].Time = log.Requests[0].Time
	}
	at := log.Requests[0].Time
	require.Equal(t, []Request{
		{Time: at, Result: Open, Site: "github.com", Address: "140.82.112.3", Port: "443", Ended: true, Sent: 5000, Received: 7000},
		{Time: at, Result: Open, Address: "140.82.112.4", Port: "22"},
		{Time: at, Result: Open, Address: "1.1.1.1", Port: "443", UDP: true},
		{Time: at, Result: Open, Site: "example.com", Address: "1.2.3.4", Port: "80", Ended: true, Sent: 5, Received: 6},
		{Time: at, Result: Failed, Address: "1.2.3.4", Port: "81", Ended: true},
	}, log.Requests)
	require.Equal(t, 1, log.Unreadable)
	require.Equal(t, int64(105), log.Lost.Unix())
}

func TestALateAnswerReplacesTheFailure(t *testing.T) {
	failed := "bubble-seen 100.000 fail 10.4.7.2:5000 tcp - 1.2.3.4 443 0 0\n"
	opened := "bubble-seen 100.000 open 10.4.7.2:5000 tcp a.example 1.2.3.4 443 0 0\n"
	ended := "bubble-seen 100.000 end 10.4.7.2:5000 tcp a.example 1.2.3.4 443 5 6\n"

	log := parseLog([]byte(failed + opened))
	require.Len(t, log.Requests, 1)
	require.Equal(t, Open, log.Requests[0].Result)
	require.False(t, log.Requests[0].Ended)

	for _, lines := range []string{failed + ended, failed + opened + ended} {
		log = parseLog([]byte(lines))
		require.Len(t, log.Requests, 1)
		require.Equal(t, Open, log.Requests[0].Result)
		require.Equal(t, int64(5), log.Requests[0].Sent)
	}
}

func TestWatchAndReadUseTheSameLog(t *testing.T) {
	var got []string
	vm := &fakeVM{run: func(args ...string) ([]byte, error) { got = args; return nil, nil }}
	cfg := config.Config{Name: "bubble-x"}
	mac, err := Watch(vm, cfg)
	require.NoError(t, err)
	require.Equal(t, []string{watchID("bubble-x"), mac, watchProgram}, got[len(got)-3:])
	require.Contains(t, watchScript, "unit=bubble-watch-$id\n")
	require.Contains(t, watchScript, `-p SyslogIdentifier="$unit"`)

	_, err = ReadLog(vm, cfg)
	require.NoError(t, err)
	require.Contains(t, got, "SYSLOG_IDENTIFIER=bubble-watch-"+watchID("bubble-x"))

	require.NoError(t, RemoveWatch(vm, cfg))
	require.Equal(t, watchID("bubble-x"), got[len(got)-1])
}

func TestWatchRulesNeverBlock(t *testing.T) {
	require.NotRegexp(t, `\b(drop|reject|queue num)\b`, watchScript)
}

func TestWatchProgram(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	out, err := exec.Command(python, "-B", "watch_test.py").CombinedOutput()
	require.NoError(t, err, "%s", out)
}
