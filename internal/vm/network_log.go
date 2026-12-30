package vm

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

const (
	networkLogMark   = "bubble-net"
	networkLogFields = 13
	networkLogLines  = "20000"
)

type RequestResult string

const (
	RequestAllowed RequestResult = "allowed"
	RequestBlocked RequestResult = "blocked"
	RequestFailed  RequestResult = "failed"
)

// NetworkRequest is one request or HTTPS connection of a sandbox to the proxy for allowed sites.
type NetworkRequest struct {
	Time   time.Time
	Result RequestResult
	// Site is empty if the proxy could not read the request.
	Site string
	Port string
	// AskedFor is the site named to the proxy, if the connection then named another one.
	AskedFor string
	// Ended is false while a connection is open, or if the proxy stopped before it could log the end.
	// Sent and Received are known only after the end.
	Ended    bool
	Sent     int64
	Received int64
}

// NetworkLog holds the requests in the order they started. Unreadable counts log lines that were cut off or damaged.
type NetworkLog struct {
	Requests   []NetworkRequest
	Unreadable int
}

// ReadNetworkLog returns what the proxy for allowed sites logged for this sandbox.
func ReadNetworkLog(vmName string, cfg config.Config) (NetworkLog, error) {
	unit := "bubble-proxy-" + limitID(limitedNetworkNameFor(cfg.Name)) + ".service"
	out, err := answerFromVM(vmName, "sudo", "journalctl", "--quiet", "--no-pager", "--output=cat", "--lines="+networkLogLines,
		"_SYSTEMD_UNIT="+unit, "_TRANSPORT=syslog")
	if err != nil {
		return NetworkLog{}, subprocess.WrapExitError("Failed to read the network log", out, err)
	}
	return parseNetworkLog(out), nil
}

type proxyLogLine struct {
	time                time.Time
	client              string
	status              string
	code                int
	tls                 string
	method, host, port  string
	serverName, problem string
	sent, received      int64
}

func parseNetworkLog(data []byte) NetworkLog {
	var log NetworkLog
	open := map[string]int{}
	for raw := range bytes.Lines(data) {
		fields := strings.Fields(string(raw))
		if len(fields) == 0 || fields[0] != networkLogMark {
			continue
		}
		line, ok := parseProxyLogLine(fields)
		if !ok {
			log.Unreadable++
			continue
		}
		if line.host == "" && line.code == 0 {
			continue
		}

		// The proxy logs an allowed HTTPS connection when it starts and again when it ends.
		started, isOpen := open[line.client]
		delete(open, line.client)
		request := line.request()
		if isOpen && line.method == "CONNECT" && request.Ended {
			request.Time = log.Requests[started].Time
			log.Requests[started] = request
			continue
		}
		if !request.Ended {
			open[line.client] = len(log.Requests)
		}
		log.Requests = append(log.Requests, request)
	}
	return log
}

func parseProxyLogLine(fields []string) (proxyLogLine, bool) {
	if len(fields) != networkLogFields {
		return proxyLogLine{}, false
	}
	value := func(i int) string {
		if fields[i] == "-" {
			return ""
		}
		return fields[i]
	}
	at, timeErr := strconv.ParseFloat(fields[1], 64)
	code, codeErr := strconv.Atoi(fields[4])
	sent, sentErr := strconv.ParseInt(fields[10], 10, 64)
	received, receivedErr := strconv.ParseInt(fields[11], 10, 64)
	if timeErr != nil || codeErr != nil || sentErr != nil || receivedErr != nil {
		return proxyLogLine{}, false
	}
	return proxyLogLine{
		time: time.UnixMilli(int64(at * 1000)), client: fields[2], status: fields[3], code: code, tls: value(5),
		method: value(6), host: value(7), port: value(8), serverName: value(9),
		sent: sent, received: received, problem: value(12),
	}, true
}

func (l proxyLogLine) request() NetworkRequest {
	r := NetworkRequest{Time: l.time, Result: RequestAllowed, Site: l.host, Port: l.port, Ended: true, Sent: l.sent, Received: l.received}
	switch {
	// The status code does not tell: a blocked HTTPS request is logged with 200.
	case strings.HasPrefix(l.status, "TCP_DENIED"):
		r.Result = RequestBlocked
	case l.tls == "terminate":
		r.Result = RequestBlocked
		if l.serverName != "" && l.serverName != l.host {
			r.Site, r.AskedFor = l.serverName, l.host
		}
	case l.host == "":
		r.Result = RequestFailed
	case l.method == "CONNECT":
		if l.tls != "splice" || l.code != 200 {
			r.Result = RequestFailed
		} else if !strings.HasPrefix(l.status, "TCP_TUNNEL") {
			r.Ended, r.Sent, r.Received = false, 0, 0
		}
	case l.problem != "":
		r.Result = RequestFailed
	}
	return r
}
