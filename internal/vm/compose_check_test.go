package vm

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"bubble/internal/config"
)

func checkCompose(body string) error {
	return checkComposeDocument([]byte(body), "/ws", false, "compose.yaml")
}

func TestComposeCheck_RefusesEscapes(t *testing.T) {
	service := func(lines string) string {
		return "services:\n  web:\n    image: nginx\n    " + strings.ReplaceAll(lines, "\n", "\n    ") + "\n"
	}
	for name, tc := range map[string]struct{ body, want string }{
		"hidden by a merge tag": {service("!!merge x-m: {privileged: true, volumes: ['/:/host']}"), "YAML tag"},
		"merge tag long form":   {service("!<tag:yaml.org,2002:merge> x-m: {privileged: true}"), "YAML tag"},
		"merge tag via alias":   {"x-k: &k !!merge x-m\n" + service("*k : {privileged: true}"), "YAML tag"},
		"tagged value":          {service("tty: !!str true"), "YAML tag"},
		"quoted merge key":      {service("\"<<\": {privileged: true}"), "privileged"},
		"list as a key":         {service("[a]: b"), "as a key"},
		"nested duplicate key":  {service("deploy: {replicas: 1, replicas: 2}"), "repeats the key"},
		"privileged":            {service("privileged: true"), "privileged"},
		"privileged false":      {service("privileged: false"), "privileged"},
		"cap_add":               {service("cap_add: [SYS_ADMIN]"), "cap_add"},
		"devices":               {service("devices: [/dev/vda:/dev/vda]"), "devices"},
		"device cgroup rules":   {service("device_cgroup_rules: ['a *:* rwm']"), "device_cgroup_rules"},
		"gpu reservation":       {service("deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}"), "reserves devices"},
		"pid":                   {service("pid: host"), "pid"},
		"ipc":                   {service("ipc: host"), "ipc"},
		"uts":                   {service("uts: host"), "uts"},
		"cgroup":                {service("cgroup: host"), "cgroup"},
		"userns":                {service("userns_mode: host"), "userns_mode"},
		"network mode":          {service("network_mode: host"), "network_mode"},
		"runtime":               {service("runtime: runc"), "runtime"},
		"security_opt":          {service("security_opt: [seccomp=unconfined]"), "security_opt"},
		"extends":               {service("extends: {file: other.yaml, service: x}"), "extends"},
		"volumes_from":          {service("volumes_from: [db]"), "volumes_from"},
		"annotations":           {service("annotations: {dev.gvisor.x: y}"), "annotations"},
		"service secrets":       {service("secrets: [s]"), "secrets"},
		"service configs":       {service("configs: [c]"), "configs"},
		"log path":              {service("logging: {driver: json-file, options: {log-path: /root/x}}"), "log-path"},
		"restart monitor label": {service("labels: {containerd.io/restart.loguri: 'binary:///bin/sh'}"), "reserved"},
		"restart label in list": {service("labels: ['containerd.io/restart.status=running']"), "reserved"},
		"project label":         {service("labels: {com.docker.compose.project: other}"), "reserved"},
		"session label":         {service("labels: {bubble.session: other}"), "reserved"},
		"variable label":        {service("labels: ['${L}']"), "uses a variable"},
		"aliased label":         {"x-l: &l {containerd.io/restart.status: running}\n" + service("labels: *l"), "reserved"},
		"merged label":          {"x-l: &l {containerd.io/restart.status: running}\n" + service("labels: {<<: *l, a: b}"), "reserved"},
		"volume label":          {service("tty: true") + "volumes: {vol: {labels: {containerd.io/x: y}}}\n", "reserved"},
		"log driver":            {service("logging: {driver: syslog}"), "syslog"},
		"key through merge":     {"x-b: &b {privileged: true}\n" + service("<<: *b"), "privileged"},
		"variable bind":         {service("volumes: ['${SRC}:/x']"), "uses a variable"},
		"variable whole volume": {service("volumes: ['$MOUNT']"), "uses a variable"},
		"variable long bind":    {service("volumes: [{type: bind, source: './${A}', target: /x}]"), "uses a variable"},
		"variable volume type":  {service("volumes: [{type: '${T}', source: data, target: /x}]"), "uses a variable"},
		"dots after a link":     {service("volumes: ['./link/../b:/data']"), "contains .."},
		"dots in env_file":      {service("env_file: link/../b.env"), "contains .."},
		"one-letter long form":  {service("volumes: [{type: volume, source: x, target: /data}]"), "not a volume name"},
		"one-letter key":        {service("tty: true") + "volumes: {x: {external: true}}\n", "at least two"},
		"one-letter real name":  {service("volumes: ['data:/data']") + "volumes: {data: {external: true, name: x}}\n", "not a volume name"},
		"control character":     {service("volumes: [\"/one\\0/two\"]"), "is not written as"},
		"variable propagation":  {service("volumes: [{type: bind, source: ./d, target: /x, bind: {propagation: '${P}'}}]"), "uses a variable"},
		"one-letter source":     {service("volumes: ['x:/data:ro']"), "one-letter"},
		"one-letter, no option": {service("volumes: ['x:/data']"), "one-letter"},
		"extra short field":     {service("volumes: ['xy:/data:/more']"), "is not written as"},
		"relative target":       {service("volumes: ['./data:ro']"), "is not written as"},
		"colon in bind source":  {service("volumes: [{type: bind, source: './a:b', target: /data}]"), "colon"},
		"colon in target":       {service("volumes: [{type: volume, target: '/one:/two'}]"), "colon"},
		"variable target":       {service("volumes: [{type: volume, target: '${T}'}]"), "uses a variable"},
		"aliased bind":          {"x-v: &v '/:/host'\n" + service("volumes: [*v]"), "absolute path"},
		"absolute long bind":    {service("volumes: [{type: bind, source: /etc, target: /x}]"), "absolute path"},
		"typeless long bind":    {service("volumes: [{source: /etc, target: /x}]"), "not supported"},
		"bind without dot":      {service("volumes: [{type: bind, source: ../up, target: /x}]"), "contains .."},
		"volume type with path": {service("volumes: [{type: volume, source: /etc, target: /x}]"), "not a volume name"},
		"path without dot":      {service("volumes: ['sub/../../etc:/x']"), "neither a volume name"},
		"home bind":             {service("volumes: ['~/x:/x']"), "home-relative"},
		"odd volume type":       {service("volumes: [{type: npipe, source: x, target: /x}]"), "npipe"},
		"variable env_file":     {service("env_file: '${F}'"), "uses a variable"},
		"absolute env_file":     {service("env_file: [{path: /etc/environment}]"), "absolute path"},
		"variable port":         {service("ports: ['${P}:80']"), "uses a variable"},
		"variable long port":    {service("ports: [{target: 80, published: '${P}'}]"), "uses a variable"},
		"include":               {"include: [other.yaml]\n" + service("tty: true"), "include"},
		"secrets":               {service("tty: true") + "secrets: {s: {file: /etc/shadow}}\n", "secrets"},
		"configs":               {service("tty: true") + "configs: {c: {file: /etc/shadow}}\n", "configs"},
		"driver_opts":           {service("tty: true") + "volumes: {vol: {driver_opts: {type: none, o: bind, device: /}}}\n", "driver_opts"},
		"volume driver":         {service("tty: true") + "volumes: {vol: {driver: nfs}}\n", "nfs"},
		"volume name path":      {service("tty: true") + "volumes: {vol: {name: /etc}}\n", "not a volume name"},
		"volume name variable":  {service("tty: true") + "volumes: {vol: {name: '${N}'}}\n", "uses a variable"},
		"second document":       {service("tty: true") + "---\nservices: {}\n", "more than one YAML document"},
		"custom tag":            {service("tty: !reset null"), "YAML tag"},
		"self reference":        {"x-a: &a {b: *a}\n" + service("tty: true"), "expand too far"},
		"no services":           {"volumes: {}\n", "no services"},
		"empty file":            {"", "no services"},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, checkCompose(tc.body), tc.want)
		})
	}
}

func TestComposeCheck_AnchorExpansionIsBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("x-0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 10; i++ {
		prev, cur := string(rune('0'+i-1)), string(rune('0'+i))
		b.WriteString("x-" + cur + ": &a" + cur + " [" + strings.TrimSuffix(strings.Repeat("*a"+prev+", ", 9), ", ") + "]\n")
	}
	b.WriteString("services: {web: {image: nginx}}\n")
	require.ErrorContains(t, checkCompose(b.String()), "expand too far")
}

func TestComposeCheck_OrdinaryFilePasses(t *testing.T) {
	require.NoError(t, checkCompose(`name: app
x-common: &common
  restart: unless-stopped
  logging: {driver: json-file, options: {max-size: 10m, max-file: "3"}}
services:
  db:
    <<: *common
    image: postgres:${PG_VERSION:-17}
    environment: {POSTGRES_PASSWORD: "${PW}"}
    volumes:
      - pgdata:/var/lib/postgresql/data
      - ./initdb:/docker-entrypoint-initdb.d:ro
      - /var/cache/anonymous
      - {type: volume, source: pgdata, target: /backup}
      - {type: tmpfs, target: /tmp}
    ports: ["5432:5432", 8080, {target: 80, published: "8081"}]
    env_file: [db.env, {path: ./more.env, required: false}]
    healthcheck: {test: [CMD, pg_isready], interval: 5s}
    deploy: {resources: {limits: {memory: 512M}}}
    networks: [back]
    labels: {traefik.enable: "true", com.example.tier: "${TIER}"}
  web:
    image: nginx
    depends_on: {db: {condition: service_healthy}}
    cap_drop: [ALL]
    labels: ["traefik.enable=true", "com.example.tier=${TIER}"]
networks:
  back:
volumes:
  pgdata:
  named: {name: other, external: true}
`))
}

func TestComposeWorkspacePaths(t *testing.T) {
	doc := parseComposeDoc(t, "services:\n  db:\n    image: x\n    volumes: ['./data:/d', 'vol:/v']\n    env_file: [db.env]\n")
	require.Equal(t, []string{"./data", ".env", "db.env"}, composeWorkspacePaths(doc))
}

func TestComposeOverride_ConfinesEveryService(t *testing.T) {
	doc := parseComposeDoc(t, "x-w: &w {image: nginx}\nservices:\n  api: *w\n  off: {image: x, profiles: [debug]}\nnetworks:\n  app:\n")
	data, err := composeOverride(doc, "proj_default")
	require.NoError(t, err)
	var got struct {
		Services map[string]struct {
			Runtime      string   `yaml:"runtime"`
			SecurityOpt  []string `yaml:"security_opt"`
			CgroupParent string   `yaml:"cgroup_parent"`
		} `yaml:"services"`
		Networks map[string]struct {
			Name     string `yaml:"name"`
			External bool   `yaml:"external"`
		} `yaml:"networks"`
	}
	require.NoError(t, yaml.Unmarshal(data, &got))
	require.Len(t, got.Services, 2)
	for name, svc := range got.Services {
		require.Equal(t, "runsc", svc.Runtime, name)
		require.Equal(t, []string{"no-new-privileges"}, svc.SecurityOpt, name)
		require.Equal(t, "bubble.slice", svc.CgroupParent, name)
	}
	require.Equal(t, "proj_default", got.Networks["app"].Name)
	require.True(t, got.Networks["app"].External)
}

func TestComposeUp_RunsTheCheckedFileOrNothing(t *testing.T) {
	const body = "services: {web: {image: nginx}}\n"
	boom := errors.New("boom")
	for name, tc := range map[string]struct {
		body    string
		arrange func()
		want    string
		started bool
	}{
		"starts":        {body: body, started: true},
		"refused file":  {body: "services: {web: {image: nginx, privileged: true}}\n", want: "privileged"},
		"escaping path": {body: body, arrange: func() { refuseEscapingPaths = func(string, string, string, []string) error { return boom } }, want: "boom"},
		"staging fails": {body: body, want: "boom", arrange: func() {
			stageComposeFiles = func(string, string, []byte, []byte) (string, string, func(), error) { return "", "", nil, boom }
		}},
		"not in a gVisor": {body: body, started: true, want: "boom", arrange: func() { verifyServicesSandboxed = func(string, string) error { return boom } }},
	} {
		t.Run(name, func(t *testing.T) {
			routeShellOutputToShellExec(t)
			origShell := runShellExec
			t.Cleanup(func() { runShellExec = origShell })
			cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
			var order, args []string
			runShellExec = composeFakeExec(t, &order, &args, nil, nil)
			stubComposeRsyncPush(t, cfg.Name, &order)
			loadComposeFile = func(string, config.Config, string, string) ([]byte, error) { return []byte(tc.body), nil }
			var staged string
			cleaned := false
			stageComposeFiles = func(_, _ string, compose, _ []byte) (string, string, func(), error) {
				staged = string(compose)
				return "/s/compose.yaml", "/s/override.yaml", func() { cleaned = true }, nil
			}
			if tc.arrange != nil {
				tc.arrange()
			}

			err := ComposeUp(cfg.Name, cfg, t.TempDir(), "compose.yaml", nil)
			if tc.want == "" {
				require.NoError(t, err)
				require.YAMLEq(t, tc.body, staged)
				require.True(t, cleaned)
			} else {
				require.ErrorContains(t, err, tc.want)
			}
			require.Equal(t, tc.started, args != nil)
		})
	}
}

func TestStagedComposeFiles_ArePrivateAndRemoved(t *testing.T) {
	origInput, origExec := runShellInput, runShellExec
	t.Cleanup(func() { runShellInput, runShellExec = origInput, origExec })
	written := map[string]string{}
	runShellInput = func(_ string, stdin []byte, args ...string) ([]byte, error) {
		script := args[len(args)-1]
		require.Contains(t, script, "umask 077")
		written[strings.Trim(script[strings.Index(script, "cat > ")+6:], "'")] = string(stdin)
		return nil, nil
	}
	var removed []string
	runShellExec = func(_ string, args ...string) ([]byte, error) { removed = args; return nil, nil }

	compose, override, cleanup, err := writeStagedComposeFiles("vm", "proj", []byte("a"), []byte("b"))
	require.NoError(t, err)
	require.Equal(t, map[string]string{compose: "a", override: "b"}, written)
	require.True(t, strings.HasPrefix(compose, "/run/bubble/compose-proj-"))
	cleanup()
	require.Equal(t, []string{"sudo", "rm", "-rf", filepath.Dir(compose)}, removed)

	again, _, _, err := writeStagedComposeFiles("vm", "proj", nil, nil)
	require.NoError(t, err)
	require.NotEqual(t, compose, again)
}

func TestCheckWorkspacePaths(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	for name, tc := range map[string]struct{ out, want string }{
		"inside":        {"/h/ws\x00/h/ws/data\x00", ""},
		"through link":  {"/h/ws\x00/etc\x00", "./data → leads outside"},
		"name prefix":   {"/h/ws\x00/h/ws-other/data\x00", "leads outside"},
		"missing entry": {"/h/ws\x00", "could not read"},
		"banner":        {"hello\n/h/ws\x00/h/ws/data\x00", "could not read"},
	} {
		t.Run(name, func(t *testing.T) {
			runShellOutput = func(string, ...string) ([]byte, []byte, error) { return []byte(tc.out), nil, nil }
			err := checkWorkspacePaths("vm", "/h/ws", "compose.yaml", []string{"./data"})
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestCheckServicesSandboxed(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	container := func(service, options string) map[string]any {
		return map[string]any{
			"ID": service, "Labels": map[string]string{"com.docker.compose.service": service},
			"Runtime": map[string]any{"Name": "io.containerd.runc.v2", "Options": map[string]string{"value": options}},
		}
	}
	const gvisor, plain = "Mg4vdXNyL2Jpbi9ydW5zY0gB", "SAE="
	decoded, err := base64.StdEncoding.DecodeString(gvisor)
	require.NoError(t, err)
	require.Contains(t, string(decoded), "/usr/bin/runsc")

	for name, tc := range map[string]struct {
		ids        string
		containers []map[string]any
		want       string
	}{
		"none running":  {},
		"all sandboxed": {ids: "a\nb\n", containers: []map[string]any{container("web", gvisor), container("db", gvisor)}},
		"one is not":    {ids: "a\nb\n", containers: []map[string]any{container("web", gvisor), container("db", plain)}, want: "outside gVisor: db"},
		"one missing":   {ids: "a\nb\n", containers: []map[string]any{container("web", gvisor)}, want: "changed while"},
	} {
		t.Run(name, func(t *testing.T) {
			runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
				if args[2] == "ps" {
					return []byte(tc.ids), nil, nil
				}
				out, err := json.Marshal(tc.containers)
				return out, nil, err
			}
			err := checkServicesSandboxed("vm", "proj")
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestComposeStack_ComesFromLabelsNotTheWorkspace(t *testing.T) {
	routeShellOutputToShellExec(t)
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	runShellExec = func(_ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl ps -q --no-trunc --filter label=com.docker.compose.project=proj -a"):
			return []byte("a\nb\nc\n"), nil
		case strings.Contains(joined, "inspect --mode=native a b c"):
			return []byte(`[
				{"ID":"a","CreatedAt":"2026-01-02T00:00:02Z","Labels":{"com.docker.compose.service":"web"}},
				{"ID":"b","CreatedAt":"2026-01-02T00:00:01Z","Labels":{"com.docker.compose.service":"db"}},
				{"ID":"c","CreatedAt":"2026-01-02T00:00:03Z","Labels":{"com.docker.compose.service":"web"}}]`), nil
		case strings.Contains(joined, "nerdctl volume ls -q --filter label=com.docker.compose.project=proj"):
			return []byte("proj_data\ncustom\n"), nil
		}
		t.Fatalf("unexpected command: %v", args)
		return nil, nil
	}
	services, err := readComposeStackServices("vm", "proj")
	require.NoError(t, err)
	require.Equal(t, []string{"db", "web"}, services)
	volumes, err := readComposeStackVolumes("vm", "proj")
	require.NoError(t, err)
	require.Equal(t, []string{"proj_data", "custom"}, volumes)

	ordered, err := composeStackFile(services, volumes, "net", true)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"services": {"db": {"image": "unused"}, "web": {"image": "unused", "depends_on": ["db"]}},
		"networks": {"default": {"name": "net"}},
		"volumes": {"v0": {"name": "proj_data"}, "v1": {"name": "custom"}}}`, string(ordered))
	empty, err := composeStackFile(nil, nil, "net", false)
	require.NoError(t, err)
	require.JSONEq(t, `{"services": {"none": {"image": "unused"}}, "networks": {"default": {"name": "net"}}}`, string(empty))
}

func TestComposeStack_NamesTheMissingService(t *testing.T) {
	require.ErrorContains(t, requireComposeService(nil, ""), "bubble compose up")
	require.ErrorContains(t, requireComposeService([]string{"db", "web"}, "api"), "it has: db, web")
	require.NoError(t, requireComposeService([]string{"db"}, "db"))
}

func TestComposeDown_DeletesOnlyTheStacksVolumes(t *testing.T) {
	cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	var args []string
	runShellExec = composeDownFakeExec(t, &args, nil, nil)
	staged := stubComposeStack(t, []string{"web"}, []string{"mine"})

	require.NoError(t, ComposeDown(SharedVMName, cfg, t.TempDir(), "compose.yaml", false))
	require.NotContains(t, *staged, "mine")
	require.NoError(t, ComposeDown(SharedVMName, cfg, t.TempDir(), "compose.yaml", true))
	require.Contains(t, *staged, `"volumes":{"v0":{"name":"mine"}}`)
}

func TestRunShellInput_PassesStdin(t *testing.T) {
	stageFakeLimactl(t, `cat`)
	out, err := runShellInput("vm", []byte("payload"), "cat")
	require.NoError(t, err)
	require.Equal(t, "payload", string(out))
}

func TestRunComposeUp_RetriesWhileContainersAreReplaced(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	inUse := func(id string) string {
		return `level=fatal msg="name-store error\nname \"p-web-1\" is already used by ID \"` + id + `\""`
	}
	for name, tc := range map[string]struct {
		outputs []string
		calls   int
		fails   bool
	}{
		"clean":                 {outputs: []string{""}, calls: 1},
		"two services replaced": {outputs: []string{inUse("aa"), inUse("bb"), ""}, calls: 3},
		"name stays taken":      {outputs: []string{inUse("aa"), inUse("aa"), ""}, calls: 2, fails: true},
		"other failure":         {outputs: []string{"pull failed", ""}, calls: 1, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			runShellExec = func(string, ...string) ([]byte, error) {
				out := tc.outputs[calls]
				calls++
				if out != "" {
					return []byte(out), errors.New("exit status 1")
				}
				return nil, nil
			}
			_, err := runComposeUp("vm", []string{"up"})
			require.Equal(t, tc.fails, err != nil)
			require.Equal(t, tc.calls, calls)
		})
	}
}

func TestCountStarted_IncludesReplacedContainers(t *testing.T) {
	require.Equal(t, 1, countStarted([]byte("level=info msg=\"Re-creating container p-web-1\"\n")))
}

func TestRewriteCompose_IsPlainAndKeepsValues(t *testing.T) {
	const body = `x-base: &base
  image: nginx
  labels: {a: "1", b: "2"}
services:
  web:
    <<: [*base, {image: other, tty: true}]
    labels: {a: "3"}
    environment:
      ZERO: 0755
      WORD: yes
      QUOTED: "0755"
      EMPTY:
      TEXT: |
        two
        lines
      VAR: ${TIER:-x}
`
	out, err := rewriteCompose([]byte(body), "compose.yaml")
	require.NoError(t, err)
	require.NotRegexp(t, `<<|[&*]base`, string(out))
	require.Contains(t, string(out), `"ZERO": 0755`)
	require.Contains(t, string(out), `"QUOTED": "0755"`)
	require.Contains(t, string(out), `"WORD": "yes"`)
	require.Contains(t, string(out), `"EMPTY": null`)
	require.Contains(t, string(out), `"VAR": "${TIER:-x}"`)
	var before, after map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(body), &before))
	require.NoError(t, yaml.Unmarshal(out, &after))
	require.Equal(t, before, after)
	again, err := rewriteCompose(out, "compose.yaml")
	require.NoError(t, err)
	require.Equal(t, string(out), string(again))
}

func TestRunComposeUp_StopsRetrying(t *testing.T) {
	orig := runShellExec
	t.Cleanup(func() { runShellExec = orig })
	calls := 0
	runShellExec = func(string, ...string) ([]byte, error) {
		calls++
		return []byte(fmt.Sprintf(`is already used by ID "%x"`, calls)), errors.New("exit status 1")
	}
	_, err := runComposeUp("vm", nil)
	require.Error(t, err)
	require.Equal(t, composeMaxReplacements+1, calls)
}
