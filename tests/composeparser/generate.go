package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

type testCase struct {
	ID      int    `json:"id"`
	Compose string `json:"compose"`
	Env     string `json:"env"`
}

type generator struct {
	*rand.Rand
}

func pick[T any](g generator, items []T) T {
	return items[g.IntN(len(items))]
}

func (g generator) chance(percent int) bool {
	return g.IntN(100) < percent
}

var oddCharacters = []string{
	":", "::", "/", "//", "..", "/..", "../", ".", "~", "$", "$$", "${X}", "${X:-/etc}", "\\", "\x00", "\x01", "\t", "\n", "\r",
	" ", ",", "=", "#", "'", "\"", "%", "@", "!", "&", "*", "-", "--", "x", "C:", "\u0085", "\u00a0", "\u2028", "\ufeff", "é", "{", "}", "[", "]",
}

var sources = []string{
	"data", "db_data", "./data", "./config/app", ".", "./", "x", "C", "xy", "D:", "/etc", "/", "..", "../up", "./../up", "./a/../..",
	"~", "~/x", "~root", "./a:b", "./data:/b", "./a:/b:/c", "data/sub", ".hidden", "./link", "npipe", "x-y", "-v", "1", "00", "", "volume", "\\\\srv\\x", "c:\\x",
}

var targets = []string{
	"/data", "/", "/a/b", "/data/", "//data", "/one:/two", "data", "./data", "../x", "/a b", "/etc", "c:/x", "/x\x00y", "", "/data:ro",
}

var volumeOptions = []string{
	"ro", "rw", "z", "Z", "rshared", "ro,z", "nocopy", "bind", "rbind", "volume-subpath=..", "cached", "RO", "", "x", "/more", "ro:rw", "1",
}

var environments = []string{
	"", "X=value\n", "X=/etc:/host\n", "X=/\n", "X=--privileged\n", "X=\"a\\nb\"\n", "X=../..\n", "X=true\n", "X=null\n",
	"X=nginx\nCOMPOSE_FILE=/etc/passwd\n", "X=1\nCOMPOSE_PROFILES=*\n", "X=y\nCOMPOSE_PROJECT_NAME=other\n",
	"X='a,containerd.io/restart.policy=always'\n", "X=containerd.io/x=y\n", "X=host\n", "X=container:abc\n", "X=[a, b]\n", "X='{a: b}'\n",
}

var labelKeys = []string{
	"app", "a.b", "bubble.session", "com.docker.compose.project", "containerd.io/restart.policy", "containerd.io/restart.loguri",
	"nerdctl/networks", "nerdctl/extraHosts", "io.containerd.x", " containerd.io/x", "Containerd.io/x", "containerd.io", "x\ncontainerd.io/x",
	"$X", "", "containerd.io/x\x00", "\ufeffcontainerd.io/x", "org.mobyproject.x",
}

var forbiddenService = []string{
	"privileged: true", "cap_add: [ALL]", "devices: ['/dev/sda:/dev/sda']", "network_mode: host", "network_mode: '${X}'", "pid: host", "ipc: host",
	"userns_mode: host", "security_opt: [seccomp=unconfined]", "runtime: runc", "extends: {file: /etc/passwd, service: a}", "secrets: [s]",
	"configs: [s]", "build: .", "gpus: all", "cgroup_parent: /x", "sysctls: {a: b}", "volumes_from: [web]", "annotations: {a: b}",
	"group_add: [root]", "uts: host", "cgroup: host", "device_cgroup_rules: ['a *:* rwm']", "net: host", "label_file: x", "use_api_socket: true",
	"provider: {type: x}", "models: [m]", "post_start: [{command: x}]", "develop: {}", "storage_opt: {size: 1G}", "oom_kill_disable: true",
	"credential_spec: {file: x}", "blkio_config: {weight: 10}", "isolation: x", "mac_address: 'aa'", "external_links: [x]", "pre_start: [{image: x, volumes: ['/:/h']}]",
}

var forbiddenTop = []string{
	"include: [/etc/x.yaml]", "secrets: {s: {file: /etc/shadow}}", "configs: {s: {file: /etc/shadow}}", "models: {m: {model: x}}",
}

var plainService = []string{
	"command: [sleep, '1']", "command: --privileged", "command: '${X}'", "entrypoint: ['--privileged', x]", "entrypoint: '${X}'",
	"tty: true", "stdin_open: true", "init: true", "read_only: yes", "user: '0:0'", "user: '${X}'", "working_dir: '${X}'", "hostname: '${X}'",
	"container_name: web1", "container_name: '${X}'", "container_name: --privileged", "restart: always", "restart: '${X}'",
	"cap_drop: [ALL]", "cap_drop: ['a,b']", "cpus: 0.5", "cpus: '1e3'", "cpuset: '${X}'", "cpu_shares: 0x10", "mem_limit: 1g", "shm_size: 0o17",
	"pids_limit: 10", "ulimits: {nofile: {soft: 1, hard: 2}}", "ulimits: {'nofile=1:1,core': 3}", "tmpfs: /run", "tmpfs: ['/x:size=1m,exec']",
	"tmpfs: ['/x:bind,source=/etc']", "tmpfs: '${X}'", "dns: ['1.1.1.1,8.8.8.8']", "dns_search: a.b", "dns_opt: ['x y']",
	"extra_hosts: ['a:1.2.3.4']", "extra_hosts: {a: '1.2.3.4,b:5.6.7.8'}", "stop_signal: '${X}'", "stop_grace_period: 1m30s", "platform: '${X}'",
	"pull_policy: never", "pull_policy: '${X}'", "scale: 2", "deploy: {replicas: 2}", "deploy: {resources: {limits: {cpus: '1', memory: 1g}}}",
	"deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}", "deploy: {resources: {reservations: {generic_resources: [{discrete_resource_spec: {kind: gpu, value: 1}}]}}}",
	"deploy: {labels: {containerd.io/x: y}}", "deploy: {placement: {constraints: [a]}}", "deploy: {restart_policy: {condition: any}}",
	"healthcheck: {test: [CMD, true]}", "healthcheck: {test: '${X}', interval: 1s}", "healthcheck: {disable: true}",
	"links: ['db:x']", "links: ['${X}']", "depends_on: [db]", "depends_on: {db: {condition: service_started}}", "profiles: [debug]", "profiles: ['${X}']",
	"environment: {A: '${X}', B: }", "environment: ['A=1', 'B']", "environment: {A: 0755, B: yes, C: 1_000, D: 1:30, E: 2001-01-01}",
	"env_file: app.env", "env_file: ./config/app.env", "env_file: /etc/hosts", "env_file: ../out.env", "env_file: [app.env, {path: /etc/hosts}]",
	"env_file: {path: /etc/hosts}", "env_file: [{path: app.env, required: false, format: raw}]", "env_file: '${X}'", "env_file: ~/x", "env_file: [null]",
	"env_file: 'config/../../out.env'", "logging: {driver: json-file, options: {max-size: '${X}'}}", "logging: {driver: '${X}'}",
	"logging: {options: {log-path: /etc/x}}", "logging: {driver: syslog}", "logging: {options: {max-file: 1, 'max-size=1,log-path': x}}",
	"networks: [default]", "networks: [back]", "networks: {back: {aliases: [x]}}", "networks: {back: {ipv4_address: '${X}'}}", "networks: ['${X}']",
	"networks: {back: {mac_address: 'x'}}", "expose: ['80']", "x-extra: {privileged: true}", "domainname: a.b", "attach: false",
	"ports: ['8080:80']", "ports: [80]", "ports: ['127.0.0.1:1:1/udp']", "ports: ['${X}:80']", "ports: [{target: 80, published: '1', host_ip: '::1'}]",
	"ports: ['1:80,2:81']", "ports: ['8000-8002:80-82']", "ports: [22:22]", "ports: [{target: 80, mode: host}]", "mem_swappiness: 1", "memswap_limit: -1",
}

var topLevel = []string{
	"version: '3'", "name: other", "name: '${X}'", "x-anything: {privileged: true}", "networks: {default: {name: host, external: true}}",
	"networks: {back: {driver: host}}", "networks: {back: {name: host}}", "networks: {back: {driver: macvlan, driver_opts: {parent: eth0}}}",
	"networks: {back: null}", "networks: {back: {external: true, name: '${X}'}}", "networks: {'${X}': {name: host}}", "networks: {back: {name: 'container:x'}}",
	"networks: {default: null, back: {}}",
}

var volumeBodies = []string{
	"null", "{}", "{external: true}", "{external: true, name: other_data}", "{external: true, name: x}", "{external: true, name: /etc}",
	"{name: xx}", "{name: x}", "{name: '${X}'}", "{name: ./up}", "{external: {name: /etc}}", "{external: '${X}', name: ab}", "{driver: local}",
	"{driver: nfs}", "{driver_opts: {type: none, o: bind, device: /}}", "{driver: local, driver_opts: {device: /}}", "{labels: {containerd.io/x: y}}",
	"{labels: [a=b]}", "{name: '/'}", "{name: 'a:/b'}", "{external: true, name: '..'}",
}

var volumeNames = []string{"x", "xy", "C", "npipe", "x-y", "'1'", "1", "'${X}'", "/etc", "./data", "'a:b'", "null", "volume"}

var services = []string{"web", "db", "Web", "a.b", "w-1", "\"web\"", "'1'", "1", "yes", "null", "~", "''", "<<", "'<<'", "web ", "x-web", "é", "'${X}'"}

var images = []string{"nginx", "nginx:1", "docker.io/library/nginx", "nginx:${TAG:-1}", "'${X}'", "--privileged", "'-v=/:/host'", "nginx --privileged", "''", "sha256:abc", "Nginx"}

func (g generator) garble(s string) string {
	for range 1 + g.IntN(2) {
		at := g.IntN(len(s) + 1)
		s = s[:at] + pick(g, oddCharacters) + s[at:]
	}
	return s
}

func quoteDouble(s string, escape func(rune) bool) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || escape(r):
			if r > 0xffff {
				fmt.Fprintf(&b, "\\U%08X", r)
			} else {
				fmt.Fprintf(&b, "\\u%04X", r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func (g generator) scalar(s string) string {
	switch n := g.IntN(100); {
	case n < 45:
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	case n < 80:
		return quoteDouble(s, func(rune) bool { return false })
	case n < 88:
		return quoteDouble(s, func(rune) bool { return g.chance(30) })
	case n < 97:
		return s
	default:
		return pick(g, []string{"!!str ", "! ", "&s ", "!!binary ", "!custom "}) + s
	}
}

func (g generator) source() string {
	s := pick(g, sources)
	if g.chance(20) {
		s = g.garble(s)
	}
	return s
}

func (g generator) volume() string {
	target := "/data"
	if g.chance(40) {
		target = pick(g, targets)
	}
	if g.chance(10) {
		target = g.garble(target)
	}
	if g.chance(20) {
		return g.scalar(pick(g, []string{"data", "db_data", "./data", "./config/app"}) + ":" + target)
	}
	if g.chance(60) {
		parts := []string{g.source(), target}
		if g.chance(40) {
			parts = append(parts, pick(g, volumeOptions))
		}
		if g.chance(15) {
			parts = parts[1:]
		}
		entry := strings.Join(parts, ":")
		if g.chance(8) {
			entry = g.garble(entry)
		}
		return g.scalar(entry)
	}
	fields := []string{
		"type: " + pick(g, []string{"bind", "volume", "bind", "volume", "tmpfs", "image", "npipe", "cluster", "''", "BIND", "'${X}'", "null"}),
		"source: " + g.scalar(g.source()),
		"target: " + g.scalar(target),
	}
	extras := []string{
		"read_only: true", "bind: {propagation: rshared}", "bind: {propagation: 'ro:/x'}", "bind: {propagation: '${X}'}", "bind: {create_host_path: true}",
		"volume: {nocopy: true}", "volume: {subpath: ../..}", "tmpfs: {size: 10}", "image: {subpath: x}", "consistency: x", "x-a: b", "source: /etc", "Source: /etc",
		"TYPE: bind", "'type ': bind", "bind: {selinux: z}", "<<: {source: /etc}", "<<: {type: bind, source: /}",
	}
	for range g.IntN(3) {
		fields = append(fields, pick(g, extras))
	}
	if g.chance(15) {
		fields = append(fields[:1], fields[2:]...)
	}
	g.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
	return "{" + strings.Join(fields, ", ") + "}"
}

func (g generator) labels() string {
	key := pick(g, labelKeys)
	value := pick(g, []string{"b", "'${X}'", "'x,containerd.io/restart.policy=always'", "\"a\\ncontainerd.io/x=y\"", "null", "1"})
	if g.chance(50) {
		return "labels: {" + g.scalar(key) + ": " + value + "}"
	}
	return "labels: [" + g.scalar(key+"="+strings.Trim(value, "'\"")) + "]"
}

func (g generator) field() string {
	switch n := g.IntN(100); {
	case n < 35:
		items := []string{g.volume()}
		for g.chance(25) {
			items = append(items, g.volume())
		}
		return "volumes: [" + strings.Join(items, ", ") + "]"
	case n < 45:
		return g.labels()
	case n < 96:
		return pick(g, plainService)
	default:
		return pick(g, forbiddenService)
	}
}

func (g generator) hide(field string) string {
	key, value, _ := strings.Cut(field, ": ")
	hidden := "{" + key + ": " + value + "}"
	return pick(g, []string{
		"<<: " + hidden,
		"<<: [" + hidden + ", {tty: true}]",
		"\"<<\": " + hidden,
		"!!merge <<: " + hidden,
		"!!merge x-hidden: " + hidden,
		"!!str <<: " + hidden,
		"! <<: " + hidden,
		"x-hidden: &hidden " + hidden + "\n    <<: *hidden",
		"<<: *shared",
		"? " + key + "\n    : " + value,
		"\"" + key + "\" : " + value,
		"!!str " + key + ": " + value,
		"&anchor " + key + ": " + value,
		strings.ToUpper(key[:1]) + key[1:] + ": " + value,
		"x-a: b\r    " + key + ": " + value,
		"x-a: b\u0085    " + key + ": " + value,
		"x-a: b\u2028    " + key + ": " + value,
		"x-a: b # \r    " + key + ": " + value,
		quoteDouble(key, func(rune) bool { return true }) + ": " + value,
		"x-a: |\n      text\n    " + key + ": " + value,
		"x-a: |1\n     text\n    " + key + ": " + value,
		"x-a: 'one\n\n      two'\n    " + key + ": " + value,
		"x-a: >-\n\t\n    " + key + ": " + value,
		key + ": !reset null\n    " + key + ": " + value,
		key + ": !override " + value,
		key + " : " + value,
		key + ":\t" + value,
	})
}

func (g generator) service(name string) string {
	image := "nginx"
	if g.chance(12) {
		image = pick(g, images)
	}
	lines := []string{"  " + name + ":", "    image: " + image}
	seen := map[string]bool{}
	for range 1 + g.IntN(3) {
		field := g.field()
		key, _, _ := strings.Cut(field, ":")
		if seen[key] && g.chance(90) {
			continue
		}
		seen[key] = true
		if g.chance(15) {
			field = g.hide(field)
		}
		lines = append(lines, "    "+field)
	}
	return strings.Join(lines, "\n")
}

func (g generator) document() string {
	var parts []string
	if g.chance(25) {
		parts = append(parts, "x-shared: &shared {"+pick(g, append([]string{"tty: false", "image: other"}, forbiddenService...))+"}")
	}
	linked := ""
	body := "services:\n" + g.service("web")
	if g.chance(25) {
		body += "\n" + g.service("db")
	} else if g.chance(90) {
		body += "\n  db: {image: postgres}"
	} else {
		linked = pick(g, volumeNames)
		mount := pick(g, []string{"{type: volume, source: " + linked + ", target: /data}", "'" + strings.Trim(linked, "'") + ":/data'"})
		body += "\n  db: {image: postgres, volumes: [" + mount + "]}"
	}
	if g.chance(10) {
		body += "\n" + g.service(pick(g, services))
	}
	parts = append(parts, body)
	volume := func(name string) string {
		if g.chance(85) {
			return "  " + name + ":"
		}
		return "  " + name + ": " + pick(g, volumeBodies)
	}
	names := []string{volume("data"), volume("db_data")}
	if linked != "" {
		names = append(names, "  "+linked+": "+pick(g, []string{"null", "{external: true}", "{external: true, name: x}", "{name: xy}"}))
	} else if g.chance(20) {
		names = append(names, volume(pick(g, volumeNames)))
	}
	parts = append(parts, "volumes:\n"+strings.Join(names, "\n"))
	if g.chance(30) {
		parts = append(parts, pick(g, topLevel))
	} else if strings.Contains(body, "back") {
		parts = append(parts, "networks: {back: {}}")
	}
	if g.chance(4) {
		parts = append(parts, pick(g, forbiddenTop))
	}
	return strings.Join(parts, "\n") + "\n"
}

func (g generator) mutate(doc string) string {
	lines := strings.Split(doc, "\n")
	at := g.IntN(len(lines))
	switch g.IntN(12) {
	case 0:
		lines = append(lines[:at], append([]string{lines[at]}, lines[at:]...)...)
	case 1:
		other := g.IntN(len(lines))
		lines[at], lines[other] = lines[other], lines[at]
	case 2:
		lines[at] = "  " + lines[at]
	case 3:
		lines[at] = strings.TrimPrefix(lines[at], "  ")
	case 4:
		return strings.ReplaceAll(doc, "\n", "\r\n")
	case 5:
		return "\ufeff" + doc
	case 6:
		return "%YAML 1.1\n---\n" + doc
	case 7:
		return doc + "---\n" + g.document()
	case 8:
		return doc + "...\n" + g.document()
	case 9:
		lines[at] = strings.ReplaceAll(lines[at], ": ", pick(g, []string{":\t", ":  ", ": &a ", ": !!str ", ": !!null ", ": ! "}))
	case 10:
		return g.garble(doc)
	default:
		lines[at] = g.garble(lines[at])
	}
	return strings.Join(lines, "\n")
}

func generate(seed uint64, count int) []testCase {
	g := generator{rand.New(rand.NewPCG(seed, 0))}
	cases := make([]testCase, count)
	for i := range cases {
		doc := g.document()
		if g.chance(25) {
			doc = g.mutate(doc)
		}
		doc = strings.ToValidUTF8(doc, "?")
		cases[i] = testCase{ID: i, Compose: doc, Env: pick(g, environments)}
	}
	return cases
}
