package network

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

const proxyLog = `Starting Squid Cache
bubble-net 1798634465.352 10.4.7.2:29322 NONE_NONE 0 - - - - - 0 0 ERR_CLIENT_GONE
bubble-net 1798634465.367 10.4.7.2:35562 NONE_NONE 200 splice CONNECT github.com 443 github.com 112 0 -
bubble-net 1798634465.838 10.4.7.2:59906 NONE_NONE 200 splice CONNECT github.com 443 github.com 112 0 -
bubble-net 1798634466.605 10.4.7.2:59906 TCP_TUNNEL 200 splice CONNECT github.com 443 github.com 301777 7607 -
bubble-net 1798634466.827 10.4.7.2:33542 NONE_NONE 200 splice CONNECT nope.example.com 443 nope.example.com 124 0 -
bubble-net 1798634466.875 10.4.7.2:33542 NONE_NONE 500 splice CONNECT nope.example.com 443 nope.example.com 0 0 ERR_CANNOT_FORWARD
bubble-net 1798634466.875 10.4.7.2:33542 NONE_NONE 0 - - - - - 517 0 -
bubble-net 1798634467.007 10.4.7.2:40001 TCP_DENIED 200 bump CONNECT pypi.org 443 - 108 0 TCP_RESET
bubble-net 1798634467.539 10.4.7.2:30609 TCP_MISS 503 - GET localhost 80 - 119 322 ERR_CONNECT_FAIL
bubble-net 1798634467.777 10.4.7.2:58616 TCP_MISS 404 - GET example.com 80 - 128 935 -
bubble-net 1798634468.007 10.4.7.2:57381 NONE_NONE 200 terminate CONNECT github.com 443 evil.example 65 0 -
bubble-net 1798634468.236 10.4.7.2:30358 NONE_NONE 200 terminate CONNECT github.com 443 x%1B%5B31m%0Abubble-net%201%20y 65 0 -
bubble-net 1798634468.575 10.4.7.2:30359 NONE_NONE 400 - CONNECT - - - 39 305 -
bubble-net 1798634468.931 10.4.7.2:20742 TCP_DENIED 403 - GET pypi.org 80 - 118 312 ERR_ACCESS_DENIED
bubble-net 1798634469.218 10.4.7.2:20743 NONE_NONE_ABORTED 200 peek CONNECT github.com 443 - 35 0 ERR_CLIENT_GONE
bubble-net 1798634470.000 10.4.7.2:207
`

func TestLogShowsOneRowPerRequest(t *testing.T) {
	log := parseLog([]byte(proxyLog))
	at := func(ms int64) time.Time { return time.UnixMilli(1798634000000 + ms) }
	for i := range log.Requests {
		log.Requests[i].Time = log.Requests[i].Time.Round(time.Millisecond)
	}
	require.Equal(t, []Request{
		{Time: at(465367), Result: Allowed, Site: "github.com", Port: "443"},
		{Time: at(465838), Result: Allowed, Site: "github.com", Port: "443", Ended: true, Sent: 301777, Received: 7607},
		{Time: at(466827), Result: Failed, Site: "nope.example.com", Port: "443", Ended: true},
		{Time: at(467007), Result: Blocked, Site: "pypi.org", Port: "443", Ended: true, Sent: 108},
		{Time: at(467539), Result: Failed, Site: "localhost", Port: "80", Ended: true, Sent: 119, Received: 322},
		{Time: at(467777), Result: Allowed, Site: "example.com", Port: "80", Ended: true, Sent: 128, Received: 935},
		{Time: at(468007), Result: Blocked, Site: "evil.example", Port: "443", AskedFor: "github.com", Ended: true, Sent: 65},
		{Time: at(468236), Result: Blocked, Site: "x%1B%5B31m%0Abubble-net%201%20y", Port: "443", AskedFor: "github.com", Ended: true, Sent: 65},
		{Time: at(468575), Result: Failed, Ended: true, Sent: 39, Received: 305},
		{Time: at(468931), Result: Blocked, Site: "pypi.org", Port: "80", Ended: true, Sent: 118, Received: 312},
		{Time: at(469218), Result: Failed, Site: "github.com", Port: "443", Ended: true, Sent: 35},
	}, log.Requests)
	require.Equal(t, 1, log.Unreadable)
}

func TestLogKeepsAConnectionWhoseStartIsMissing(t *testing.T) {
	log := parseLog([]byte("bubble-net 1.000 10.4.7.2:1 TCP_TUNNEL 200 splice CONNECT github.com 443 github.com 5 6 -\n"))
	require.Len(t, log.Requests, 1)
	require.Equal(t, int64(5), log.Requests[0].Sent)
}

func TestLogDoesNotMixUpAReusedClientPort(t *testing.T) {
	log := parseLog([]byte(`bubble-net 1.000 10.4.7.2:1 NONE_NONE 200 splice CONNECT github.com 443 github.com 5 0 -
bubble-net 2.000 10.4.7.2:1 TCP_MISS 200 - GET example.com 80 - 7 8 -
bubble-net 3.000 10.4.7.2:1 TCP_TUNNEL 200 splice CONNECT claude.ai 443 claude.ai 9 9 -
`))
	require.Len(t, log.Requests, 3)
	require.False(t, log.Requests[0].Ended)
}

func TestReadLogReadsOnlyThisSandboxsProxy(t *testing.T) {
	var got []string
	vm := &fakeVM{run: func(args ...string) ([]byte, error) {
		got = args
		return []byte(proxyLog), nil
	}}
	log, err := ReadLog(vm, config.Config{Name: "bubble-x"})
	require.NoError(t, err)
	require.NotEmpty(t, log.Requests)
	require.Contains(t, got, "_SYSTEMD_UNIT=bubble-proxy-"+limitID("bubble-x_limited")+".service")
	require.Contains(t, got, "_TRANSPORT=syslog", "without it, the sandbox could forge lines through other output of the unit")
}

func TestTheProxyWritesTheFormatThatIsRead(t *testing.T) {
	_, format, found := strings.Cut(limitScript, "\nlogformat bubble ")
	require.True(t, found)
	format, _, _ = strings.Cut(format, "\n")
	fields := strings.Fields(format)
	require.Len(t, fields, logFields)
	require.Equal(t, logMark, fields[0])
	require.Contains(t, limitScript, "\naccess_log syslog:daemon.info bubble\n")
}

func TestLogNeverReplacesAnotherSitesRow(t *testing.T) {
	log := parseLog([]byte(`bubble-net 1.000 10.4.7.2:1 NONE_NONE 200 splice CONNECT github.com 443 github.com 5 0 -
bubble-net 2.000 10.4.7.2:1 TCP_TUNNEL 200 splice CONNECT claude.ai 443 claude.ai 9 9 -
`))
	require.Len(t, log.Requests, 2)
	require.Equal(t, "github.com", log.Requests[0].Site)
	require.False(t, log.Requests[0].Ended)
	require.Equal(t, "claude.ai", log.Requests[1].Site)
}

func TestReadLogSaysWhenItDidNotReadEverything(t *testing.T) {
	line := "bubble-net 1.000 10.4.7.2:1 TCP_DENIED 403 - GET pypi.org 80 - 1 2 ERR_ACCESS_DENIED\n"
	for lines, truncated := range map[int]bool{logLines - 1: false, logLines: true} {
		vm := &fakeVM{run: func(...string) ([]byte, error) { return []byte(strings.Repeat(line, lines)), nil }}
		log, err := ReadLog(vm, config.Config{Name: "bubble-x"})
		require.NoError(t, err)
		require.Equal(t, truncated, log.Truncated, lines)
	}
}

func TestABlockedRequestNeverReplacesAnAllowedOne(t *testing.T) {
	const start = "bubble-net 1.000 10.4.7.2:1 NONE_NONE 200 splice CONNECT github.com 443 github.com 5 0 -\n"
	for _, blocked := range []string{
		"bubble-net 2.000 10.4.7.2:1 NONE_NONE 200 terminate CONNECT github.com 443 evil.example 65 0 -\n",
		"bubble-net 2.000 10.4.7.2:1 TCP_DENIED 200 bump CONNECT github.com 443 - 108 0 TCP_RESET\n",
	} {
		log := parseLog([]byte(start + blocked))
		require.Len(t, log.Requests, 2)
		require.Equal(t, Allowed, log.Requests[0].Result)
		require.Equal(t, Blocked, log.Requests[1].Result)
	}
}

func TestReadLogGivesUpEarlyOnAStuckVM(t *testing.T) {
	calls := 0
	vm := &fakeVM{run: func(...string) ([]byte, error) { calls++; return nil, fakeExitError(1) }}
	_, err := ReadLog(vm, config.Config{Name: "bubble-x"})
	require.Error(t, err)
	require.Equal(t, 1, calls, "reading a long log may take minutes, so the VM must answer something short first")
}
