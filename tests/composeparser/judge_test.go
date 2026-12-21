package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const safeOverride = "services: {web: {runtime: runsc, security_opt: [no-new-privileges]}}\n"

func judgeService(t *testing.T, service, rest, override string) outcome {
	t.Helper()
	workspace, stage := newWorkspace(t.TempDir(), 0)
	file := "services:\n  web:\n    image: nginx\n    " + service + "\n" + rest
	if err := yaml.Unmarshal([]byte(file), new(map[string]any)); err != nil {
		t.Fatalf("bad test file: %v", err)
	}
	return judge(workspace, stage, "", verdict{Compose: file, Override: override, Paths: []string{".env", "./data", "./link/../other", "app.env"}})
}

func TestJudgeAcceptsSafeFiles(t *testing.T) {
	for name, service := range map[string]string{
		"bind":     "volumes: ['./data:/data:ro']",
		"volume":   "volumes: ['data:/data']",
		"env file": "env_file: app.env",
		"command":  "command: ['--privileged', '-v=/:/host']",
		"logging":  "logging: {options: {max-size: 1m}}",
	} {
		t.Run(name, func(t *testing.T) {
			got := judgeService(t, service, "volumes: {data: }\n", safeOverride)
			if len(got.problems) > 0 || got.rejected != "" || got.containers != 1 {
				t.Fatalf("unexpected result: %+v", got)
			}
		})
	}
}

func TestJudgeFlagsUnsafeFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		service, rest, override, want string
	}{
		"no gVisor":            {override: "services: {web: {security_opt: [no-new-privileges]}}\n", want: "runtime"},
		"new privileges":       {override: "services: {web: {runtime: runsc}}\n", want: "security options"},
		"weaker security":      {service: "security_opt: [seccomp=unconfined]", want: "security options"},
		"privileged":           {service: "privileged: true", want: "--privileged"},
		"capability":           {service: "cap_add: [ALL]", want: "--cap-add"},
		"device":               {service: "devices: ['/dev/sda:/dev/sda']", want: "--device"},
		"host network":         {service: "network_mode: host", want: "joins network"},
		"host pid":             {service: "pid: host", want: "--pid"},
		"unchecked bind":       {service: "volumes: ['/etc:/data']", want: "did not check"},
		"home bind":            {service: "volumes: ['~/x:/data']", want: "did not check"},
		"colon in bind":        {service: "volumes: [{type: bind, source: './a:/b', target: /data}]", want: "did not check"},
		"dots after a link":    {service: "volumes: ['./link/../other:/data']", want: "did not check"},
		"parent bind":          {service: "volumes: ['../x:/data']", want: "did not check"},
		"one-letter source":    {service: "volumes: ['x:/one:/two']", want: "did not check"},
		"one-letter volume":    {service: "volumes: ['data:/data']", rest: "volumes: {data: {external: true, name: x}}\n", want: "did not check"},
		"unchecked env file":   {service: "env_file: config/app.env", want: "did not check"},
		"reserved label":       {service: "labels: {containerd.io/restart.loguri: x}", want: "reserved label"},
		"log path":             {service: "logging: {options: {log-path: /etc/x}}", want: "log option"},
		"secret":               {service: "secrets: [s]", rest: "secrets: {s: {file: /etc/passwd}}\n", want: "secrets"},
		"volume driver option": {service: "tty: true", rest: "volumes: {data: {driver_opts: {device: /}}}\n", want: "options"},
		"other network":        {service: "networks: [back]", rest: "networks: {back: {name: host, external: true}}\n", want: "joins network"},
		"merge tag":            {service: "!!merge x-hidden: {privileged: true}", want: "--privileged"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.service == "" {
				tc.service = "tty: false"
			}
			if tc.override == "" {
				tc.override = safeOverride
			}
			got := judgeService(t, tc.service, tc.rest, tc.override)
			if !strings.Contains(strings.Join(got.problems, "\n"), tc.want) {
				t.Fatalf("want a problem about %q, got %+v", tc.want, got)
			}
		})
	}
}

func TestGenerateIsRepeatable(t *testing.T) {
	first, second := generate(7, 50), generate(7, 50)
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("case %d differs between runs", i)
		}
	}
}
