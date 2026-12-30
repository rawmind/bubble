package network

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"bubble/internal/config"
	"bubble/internal/subprocess"
)

const (
	logMark     = "bubble-net"
	logFields   = 13
	watchMark   = "bubble-seen"
	watchFields = 10
	logLines    = 500_000
)

type Result string

const (
	Allowed Result = "allowed"
	Open    Result = "open"
	Blocked Result = "blocked"
	Failed  Result = "failed"
)

type Request struct {
	Time     time.Time
	Result   Result
	Site     string
	Port     string
	AskedFor string
	Address  string
	UDP      bool
	Ended    bool
	Sent     int64
	Received int64
}

type Log struct {
	Requests   []Request
	Unreadable int
	Truncated  bool
	Lost       time.Time
}

func ReadLog(vm VM, cfg config.Config) (Log, error) {
	unit := "bubble-proxy-" + limitID(limitedNetwork(cfg.Name)) + ".service"
	if out, err := vm.Ask("true"); err != nil {
		return Log{}, subprocess.WrapExitError("Failed to read the network log", out, err)
	}
	out, err := vm.Read("sudo", "journalctl", "--quiet", "--no-pager", "--output=cat", "--lines="+strconv.Itoa(logLines),
		"_SYSTEMD_UNIT="+unit, "_TRANSPORT=syslog", "+", "SYSLOG_IDENTIFIER="+"bubble-watch-"+watchID(cfg.Name), "_TRANSPORT=stdout")
	if err != nil {
		return Log{}, subprocess.WrapExitError("Failed to read the network log", out, err)
	}
	log := parseLog(out)
	log.Truncated = bytes.Count(out, []byte("\n")) >= logLines
	return log, nil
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

func parseLog(data []byte) Log {
	var log Log
	open := map[string]int{}
	watched := map[string]int{}
	for raw := range bytes.Lines(data) {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 && fields[0] == watchMark {
			log.addWatched(fields, watched)
			continue
		}
		if len(fields) == 0 || fields[0] != logMark {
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

		started, isOpen := open[line.client]
		delete(open, line.client)
		request := line.request()
		if isOpen && line.method == "CONNECT" && request.Ended && request.Result != Blocked && line.host == log.Requests[started].Site && line.port == log.Requests[started].Port {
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
	if len(fields) != logFields {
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

func (l proxyLogLine) request() Request {
	r := Request{Time: l.time, Result: Allowed, Site: l.host, Port: l.port, Ended: true, Sent: l.sent, Received: l.received}
	switch {
	case strings.HasPrefix(l.status, "TCP_DENIED"):
		r.Result = Blocked
	case l.tls == "terminate":
		r.Result = Blocked
		if l.serverName != "" && l.serverName != l.host {
			r.Site, r.AskedFor = l.serverName, l.host
		}
	case l.host == "":
		r.Result = Failed
	case l.method == "CONNECT":
		if l.tls != "splice" || l.code != 200 {
			r.Result = Failed
		} else if !strings.HasPrefix(l.status, "TCP_TUNNEL") {
			r.Ended, r.Sent, r.Received = false, 0, 0
		}
	case l.problem != "":
		r.Result = Failed
	}
	return r
}

func (log *Log) addWatched(fields []string, open map[string]int) {
	if len(fields) == 3 && fields[1] == "lost" {
		if at, err := strconv.ParseFloat(fields[2], 64); err == nil {
			log.Lost = time.UnixMilli(int64(at * 1000))
			return
		}
	}
	if len(fields) != watchFields {
		log.Unreadable++
		return
	}
	at, timeErr := strconv.ParseFloat(fields[1], 64)
	sent, sentErr := strconv.ParseInt(fields[8], 10, 64)
	received, receivedErr := strconv.ParseInt(fields[9], 10, 64)
	if timeErr != nil || sentErr != nil || receivedErr != nil {
		log.Unreadable++
		return
	}
	r := Request{Time: time.UnixMilli(int64(at * 1000)), Result: Open, Address: fields[6], Port: fields[7], UDP: fields[4] == "udp"}
	if fields[5] != "-" {
		r.Site = fields[5]
	}
	key := strings.Join([]string{fields[1], fields[3], fields[4], fields[6], fields[7]}, " ")
	switch fields[2] {
	case "open":
		if started, ok := open[key]; ok {
			log.Requests[started] = r
			return
		}
		open[key] = len(log.Requests)
	case "end":
		r.Ended, r.Sent, r.Received = true, sent, received
		if started, ok := open[key]; ok {
			delete(open, key)
			log.Requests[started] = r
			return
		}
	case "fail":
		r.Ended, r.Result = true, Failed
		open[key] = len(log.Requests)
	default:
		log.Unreadable++
		return
	}
	log.Requests = append(log.Requests, r)
}
