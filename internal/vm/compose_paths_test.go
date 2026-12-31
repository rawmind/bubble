package vm

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"bubble/internal/config"
)

const composePathsHarness = `
import os, sys, json, threading, time
module = {"__name__": "compose_paths"}
exec(sys.argv[1], module)
top = sys.argv[2]
module["PINS"], module["RECORDS"] = top + "/run", top + "/records"
mounts = {}
module["is_mounted"] = lambda target: target in mounts
module["unmount"] = lambda target: mounts.pop(target, None)
def bind_mount(fd, target):
    mounts[target] = os.readlink("/proc/self/fd/%d" % fd)
module["bind_mount"] = bind_mount
ws, outside = top + "/ws", top + "/outside"
`

func runComposePathsHarness(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc and O_PATH")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for _, dir := range []string{"ws/data/deep", "ws/conf", "outside"} {
		require.NoError(t, os.MkdirAll(filepath.Join(top, dir), 0o755))
	}
	for _, file := range []string{"ws/conf/app.env", "ws/.env", "outside/secret"} {
		require.NoError(t, os.WriteFile(filepath.Join(top, file), []byte(filepath.Base(file)), 0o644))
	}
	out, err := exec.Command("python3", "-I", "-c", composePathsHarness+script, composePathsProgram, top).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func TestComposePathsProgram_PinsWhatItChecked(t *testing.T) {
	out := runComposePathsHarness(t, `
os.symlink("data", ws + "/inner"); os.symlink(outside, ws + "/leak"); os.symlink("/", ws + "/data/root"); os.mkfifo(ws + "/pipe")
got = module["up"]("proj", ws, [".", "./data", "./inner", "./new/dir", "./leak", "./data/root/etc", "./pipe"], [".env", "conf/app.env", "missing.env", "leak/secret"])
assert got["escaped"] == ["leak/secret", "./leak", "./data/root/etc"], got
assert len(got["failed"]) == 1 and got["failed"][0].startswith("./pipe"), got
assert got["binds"]["."] == ws, got
assert mounts[got["binds"]["./data"]] == ws + "/data", mounts
assert mounts[got["binds"]["./inner"]] == ws + "/data", mounts
assert mounts[got["binds"]["./new/dir"]] == ws + "/new/dir", mounts
assert len(mounts) == 3, mounts
assert open(got["envs"]["conf/app.env"]).read() == "app.env"
assert os.stat(got["envs"]["conf/app.env"]).st_mode & 0o777 == 0o600
assert os.path.basename(got["envs"][".env"]) == ".env" and open(got["envs"][".env"]).read() == ".env"
assert not os.path.exists(got["envs"]["missing.env"])
os.unlink(ws + "/.env")
again = module["up"]("proj", ws, ["./data"], [".env"])
assert again["binds"]["./data"] == got["binds"]["./data"], "a new path would recreate the containers"
assert not os.path.exists(again["envs"][".env"]), "a deleted .env must not live on"
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_RefreshAndDrop(t *testing.T) {
	out := runComposePathsHarness(t, `
got = module["up"]("proj", ws, [".", "./data", "./conf/app.env"], [])
mounts.clear()
assert module["refresh"]("proj") == {"escaped": [], "failed": []}
assert sorted(mounts.values()) == [ws + "/conf/app.env", ws + "/data"], mounts
os.rename(ws + "/data", ws + "/old"); os.symlink(outside, ws + "/data")
kept = dict(mounts)
assert module["refresh"]("proj")["escaped"] == ["./data"]
assert mounts[got["binds"]["./data"]] == kept[got["binds"]["./data"]]
os.unlink(ws + "/data")
assert module["refresh"]("proj") == {"escaped": [], "failed": []}, "a running service keeps a deleted folder"
mounts.pop(got["binds"]["./data"])
assert "missing" in module["refresh"]("proj")["failed"][0]
module["drop"]("proj")
assert not mounts and not os.path.exists(top + "/run/proj") and not os.listdir(top + "/records")
assert module["refresh"]("proj") == {"escaped": [], "failed": []}
assert os.path.exists(ws + "/conf/app.env") and os.path.exists(outside + "/secret")
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_ASwapNeverLeadsOutside(t *testing.T) {
	out := runComposePathsHarness(t, `
stop = False
swaps = 0
def swap():
    global swaps
    while not stop:
        for real, away in ((ws + "/data", outside), (ws + "/conf", top)):
            try:
                os.rename(real, ws + "/held")
                os.symlink(away, real)
                swaps += 1
                os.unlink(real)
                os.rename(ws + "/held", real)
            except OSError:
                os.rename(real, ws + "/junk%d" % time.monotonic_ns())
                os.rename(ws + "/held", real)
before = os.stat(outside).st_mtime_ns, sorted(os.listdir(top)), os.stat(top).st_ino
secret, away = os.stat(outside).st_ino, os.stat(top).st_ino
thread = threading.Thread(target=swap); thread.start()
opened = refused = 0
end = time.time() + 3
try:
    while time.time() < end:
        for path in ("data", "data/deep", "data/made/here", "conf/outside", "conf/app.env"):
            try:
                fd = module["open_inside"](ws, path, True)
            except (module["Escapes"], module["Moved"], FileNotFoundError):
                refused += 1
                continue
            opened += 1
            info = os.fstat(fd)
            os.close(fd)
            assert info.st_ino not in (secret, away), "opened a folder outside the workspace"
finally:
    stop = True; thread.join()
assert (os.stat(outside).st_mtime_ns, sorted(os.listdir(top)), os.stat(top).st_ino) == before, "wrote outside the workspace"
assert opened > 50 and refused > 0 and swaps > 50, (opened, refused, swaps)
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestUseSafeComposePaths(t *testing.T) {
	const body = `services:
  db:
    image: x
    volumes: ['./data:/d:ro', 'vol:/v', /anon, '.:/ws', {type: bind, source: ./conf, target: /c, read_only: true}, {type: volume, source: vol, target: /w}]
    env_file: [db.env, {path: ./more.env, required: false}]
  one: {image: y, env_file: db.env}
  none: {image: z, env_file: null}
volumes: {vol: {}}
`
	doc := parseComposeDoc(t, body)
	binds, envs := composeWorkspacePaths(doc)
	require.Equal(t, []string{".", "./conf", "./data"}, binds)
	paths := safeComposePaths{
		Binds: map[string]string{".": "/ws", "./conf": "/p/conf", "./data": "/p/data"},
		Envs:  map[string]string{".env": "/e/.env", "db.env": "/e/db", "./more.env": "/e/more"},
	}
	require.Len(t, envs, 3)
	got, err := useSafeComposePaths([]byte(body), paths, "compose.yaml")
	require.NoError(t, err)
	require.YAMLEq(t, `services:
  db:
    image: x
    volumes: ['/p/data:/d:ro', 'vol:/v', /anon, '/ws:/ws', {type: bind, source: /p/conf, target: /c, read_only: true}, {type: volume, source: vol, target: /w}]
    env_file: [/e/db, {path: /e/more, required: false}]
  one: {image: y, env_file: /e/db}
  none: {image: z, env_file: null}
volumes: {vol: {}}
`, string(got))

	delete(paths.Binds, "./data")
	_, err = useSafeComposePaths([]byte(body), paths, "compose.yaml")
	require.ErrorContains(t, err, "no safe path")
}

func TestPrepareComposePaths_RefusesProblems(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	doc := parseComposeDoc(t, "services: {db: {image: x, volumes: ['./data:/d']}}\n")
	for name, tc := range map[string]struct{ out, want string }{
		"safe":        {`bubble-compose-paths {"binds":{"./data":"/p/d"},"envs":{".env":"/e/.env"}}`, ""},
		"escaped":     {`bubble-compose-paths {"escaped":["./data"]}`, "./data → leads outside"},
		"failed":      {`bubble-compose-paths {"failed":["./data → kept changing"]}`, "kept changing"},
		"not covered": {`bubble-compose-paths {"envs":{".env":"/e/.env"}}`, "no safe path"},
		"noise":       {"hello", "could not read"},
	} {
		t.Run(name, func(t *testing.T) {
			runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
				require.Equal(t, []string{"sudo", "/usr/bin/python3", "-I", "-c", composePathsProgram}, args[:5])
				var request composePathsRequest
				require.NoError(t, json.Unmarshal([]byte(args[5]), &request))
				require.Equal(t, composePathsRequest{Action: "up", Project: "proj", Workspace: "/h/ws", Binds: []string{"./data"}, Envs: []string{".env"}}, request)
				return []byte(tc.out + "\n"), nil, nil
			}
			_, err := prepareComposePaths("vm", "proj", "/h/ws", "compose.yaml", doc)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestRefreshPinnedPaths_RefusesServicesOfAnOlderBubble(t *testing.T) {
	for name, tc := range map[string]struct{ source, want string }{
		"pinned":         {"/run/bubble/pins/p/binds/1", ""},
		"whole project":  {"/home/testuser/workspace", ""},
		"swappable path": {"/home/testuser/workspace/data", "older bubble started these compose services: db"},
	} {
		t.Run(name, func(t *testing.T) {
			orig := runShellOutput
			t.Cleanup(func() { runShellOutput = orig })
			cfg := testConfig(t)
			refreshed := false
			runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
				joined := strings.Join(args, " ")
				switch {
				case strings.Contains(joined, "echo $HOME"):
					return []byte("/home/testuser\n"), nil, nil
				case strings.Contains(joined, "nerdctl ps"):
					return []byte("abc\n"), nil, nil
				case strings.Contains(joined, "nerdctl inspect"):
					return []byte(`[{"ID":"abc","Labels":{"com.docker.compose.service":"db"},"Spec":{"mounts":[{"source":"` + tc.source + `"}]}}]`), nil, nil
				case strings.Contains(joined, `"action":"refresh"`):
					refreshed = true
					return []byte("bubble-compose-paths {}\n"), nil, nil
				}
				t.Fatalf("unexpected command: %v", args)
				return nil, nil, nil
			}
			err := refreshPinnedPaths(cfg.Name, cfg)
			if tc.want == "" {
				require.NoError(t, err)
				require.True(t, refreshed)
				return
			}
			require.ErrorContains(t, err, tc.want)
			require.False(t, refreshed)
		})
	}
}

func TestClaimSharedVolumes(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	owners := map[string]string{"victim_pgdata": "victim", "mine_old": "mine", "byhand": ""}
	runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
		name := args[len(args)-1]
		owner, exists := owners[name]
		if args[3] == "create" {
			require.Contains(t, args, "com.docker.compose.project=mine")
			if !exists {
				owners[name] = "mine"
			}
			return []byte(name), nil, nil
		}
		if !exists {
			return []byte("[]"), []byte(`level=warning msg="volume \"x\": not found"`), errors.New("exit status 1")
		}
		labels := map[string]string{}
		if owner != "" {
			labels["com.docker.compose.project"] = owner
		}
		out, err := json.Marshal([]map[string]any{{"Name": name, "Labels": labels}})
		return out, nil, err
	}
	for name, tc := range map[string]struct{ volumes, want string }{
		"new volume":          {"{data: }", ""},
		"own old volume":      {"{old: }", ""},
		"own by name":         {"{x1: {name: mine_old}}", ""},
		"own external":        {"{x1: {name: mine_old, external: true}}", ""},
		"other's by external": {"{x1: {name: victim_pgdata, external: true}}", "belongs to the project victim"},
		"other's by key":      {"{victim_pgdata: {external: true}}", "belongs to the project victim"},
		"other's by name":     {"{x1: {name: victim_pgdata}}", "belongs to the project victim"},
		"made by hand":        {"{byhand: {external: true}}", "was not made by this project"},
		"missing external":    {"{gone: {external: true}}", "does not exist"},
		"external false":      {"{victim_pgdata: {external: false}}", ""},
	} {
		t.Run(name, func(t *testing.T) {
			doc := parseComposeDoc(t, "services: {db: {image: x}}\nvolumes: "+tc.volumes+"\n")
			err := claimSharedVolumes("vm", "mine", "compose.yaml", doc)
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.want)
		})
	}
	require.Equal(t, "victim", owners["victim_pgdata"])
}

func TestComposeUp_ClaimsVolumesOnlyInTheSharedVM(t *testing.T) {
	for name, shared := range map[string]bool{"shared": true, "own": false} {
		t.Run(name, func(t *testing.T) {
			routeShellOutputToShellExec(t)
			origShell, origClaim := runShellExec, claimComposeVolumes
			t.Cleanup(func() { runShellExec, claimComposeVolumes = origShell, origClaim })
			cfg := sharedSyncTestConfig(t, "bubble-compose-0000000000000000")
			vmName := cfg.Name
			if shared {
				vmName = SharedVMName
			}
			var order, args []string
			runShellExec = composeFakeExec(t, &order, &args, nil, nil)
			stubComposeRsyncPush(t, vmName, &order)
			loadComposeFile = func(string, config.Config, string, string) ([]byte, error) {
				return []byte("services: {web: {image: nginx}}\n"), nil
			}
			claimed := false
			claimComposeVolumes = func(string, string, string, composeDoc) error {
				claimed = true
				return errors.New("not yours")
			}
			err := ComposeUp(vmName, cfg, t.TempDir(), "compose.yaml", nil)
			require.Equal(t, shared, claimed)
			if shared {
				require.ErrorContains(t, err, "not yours")
				require.Nil(t, args, "nothing may start")
			} else {
				require.NoError(t, err)
			}
		})
	}
}
