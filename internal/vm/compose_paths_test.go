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
	"bubble/internal/network"
)

const composePathsHarness = `
import os, sys, json, threading, time
module = {"__name__": "compose_paths"}
exec(sys.argv[1], module)
top = sys.argv[2]
module["PINS"], module["RECORDS"], module["STAGED"] = top + "/run", top + "/records", top + "/staged"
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
assert got["missing"] == ["missing.env"] and not os.path.exists(got["envs"]["missing.env"])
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
assert module["refresh"]("proj") == {"escaped": [], "failed": [], "kept": [], "unmounted": [], "lost": []}
assert sorted(mounts.values()) == [ws + "/conf/app.env", ws + "/data"], mounts
os.rename(ws + "/data", ws + "/old"); os.symlink(outside, ws + "/data")
kept = dict(mounts)
assert module["refresh"]("proj")["kept"] == ["./data → now leads outside the workspace"]
assert mounts[got["binds"]["./data"]] == kept[got["binds"]["./data"]]
os.unlink(ws + "/data")
assert "missing" in module["refresh"]("proj")["kept"][0], "a running service keeps a deleted folder"
mounts.pop(got["binds"]["./data"])
assert "missing" in module["refresh"]("proj")["failed"][0]
module["drop"]("proj")
assert not mounts and not os.path.exists(top + "/run/proj") and not os.listdir(top + "/records")
assert module["refresh"]("proj") == {"escaped": [], "failed": [], "kept": [], "unmounted": [], "lost": []}
assert os.path.exists(ws + "/conf/app.env") and os.path.exists(outside + "/secret")
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_SettleForgetsWhatNoServiceUses(t *testing.T) {
	out := runComposePathsHarness(t, `
got = module["up"]("proj", ws, ["./data", "./conf"], [])["binds"]
assert module["settle"]("proj", [got["./data"]]) == {"unmounted": []}
assert list(mounts) == [got["./data"]], mounts
os.rename(ws + "/conf", ws + "/gone")
mounts.clear()
assert module["refresh"]("proj")["failed"] == [], "a folder that no service uses must not block a restart"
mounts.clear()
open(got["./data"] + "/written", "w").close()
for answer in (module["settle"]("proj", [got["./data"]]), module["up"]("proj", ws, ["./data"], [], [got["./data"]]), module["refresh"]("proj", [got["./data"]])):
    assert answer["unmounted"] == [got["./data"]], answer
assert not mounts, "a new mount would hide that a service still runs on the wrong folder"
assert module["up"]("proj", ws, ["./data"], [])["failed"] == [], "a folder that was filled by mistake must not block the next start"
assert os.path.isdir(ws + "/data/deep")
module["drop"]("proj")
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_NoticesADownDuringUp(t *testing.T) {
	out := runComposePathsHarness(t, `
used = [module["up"]("proj", ws, ["./data"], [])["binds"]["./data"]]
module["drop"]("proj")
os.makedirs(used[0])
assert module["settle"]("proj", used) == {"unmounted": used}
assert module["up"]("proj", ws, ["./data"], [], used)["unmounted"] == used
module["drop"]("proj")
assert module["up"]("proj", ws, ["./data"], [], used)["unmounted"] == [], "after a restart of the VM the folder is not there yet"
assert module["settle"]("proj", used) == {"unmounted": []}
module["drop"]("proj")
assert module["settle"]("proj", used) == {"unmounted": used}, "a folder that is gone is not mounted either"
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_ADamagedRecordDoesNotBlock(t *testing.T) {
	out := runComposePathsHarness(t, `
sys.stderr = open(os.devnull, "w")
module["up"]("proj", ws, ["./data"], [])
for text in ("", "[]", "{}", '{"workspace": "x", "binds": 1}', "\\xff"):
    with open(module["RECORDS"] + "/proj.json", "w") as record:
        record.write(text)
    module["refresh"]("proj"); module["settle"]("proj", [])
    with open(module["RECORDS"] + "/proj.json", "w") as record:
        record.write(text)
    got = module["up"]("proj", ws, ["./data"], [])
    assert got["failed"] == [] and len(mounts) == 1, (text, got)
    assert module["read_record"]("proj")["binds"] == ["./data"]
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_RestartWithoutARecordSaysWhatIsLost(t *testing.T) {
	out := runComposePathsHarness(t, `
import io, contextlib
def call(request):
    sys.argv = ["x", json.dumps({"project": "proj", **request}), "program"]
    text = io.StringIO()
    with contextlib.redirect_stdout(text):
        module["main"]()
    return json.loads(text.getvalue().split(" ", 1)[1])
module["install"] = lambda program: None
start = {"action": "up", "workspace": ws, "binds": ["./data"], "envs": []}
used = [call({**start, "used": []})["binds"]["./data"]]
restart = {"action": "refresh", "used": used}
assert call(restart)["lost"] == []
mounts.clear()
assert call(restart)["unmounted"] == used
assert call({**start, "used": used})["unmounted"] == used
os.rmdir(used[0])
os.unlink(module["RECORDS"] + "/proj.json")
got = call(restart)
assert got["lost"] == used and got["unmounted"] == [], got
assert call({**start, "used": used})["binds"], "up must bring them back"
assert call(restart)["lost"] == []
os.unlink(module["RECORDS"] + "/proj.json")
assert call(restart)["lost"] == used, "a mount that restart cannot renew"
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_StopEndsOnlyLeftoversOfThisStack(t *testing.T) {
	out := runComposePathsHarness(t, `
import subprocess
os.chdir(top)
for name in ("compose", "run"):
    with open(name, "w") as script:
        script.write("sleep 50 & echo $!; wait")
def start(*argv):
    p = subprocess.Popen(["nerdctl", *argv], executable="/bin/sh", stdout=subprocess.PIPE, text=True, start_new_session=True)
    return p, int(p.stdout.readline())
def lives(pid):
    return pid in module["processes"]()
module["GRACE"] = 1
proj = "proj%d" % os.getpid()
label = "-l=com.docker.compose.project="
staged = {}
def flags(project, tag):
    staged[tag] = folder = "%s/compose-%s-%s" % (module["STAGED"], project, tag * 16)
    os.makedirs(folder)
    return ["-f", folder + "/compose.yaml", "-f", folder + "/override.yaml", "--project-directory", "/d"]
gone = [start("compose", "-p", proj, *flags(proj, tag), verb) for tag, verb in zip("abc", ("up", "down", "restart"))] + [start("run", label + proj, "x")]
stay = [start("compose", "-p", proj + "-2", *flags(proj + "-2", "d"), "up"), start("compose", "-p", proj, *flags(proj, "e"), "logs", "up"), start("run", label + proj + "-2", "x")]
try:
    module["stop"](proj)
    for p, child in gone:
        assert not lives(p.pid) and not lives(child), p.args
    assert [tag for tag in "abcde" if os.path.exists(staged[tag])] == ["d", "e"]
    for p, child in stay:
        assert lives(p.pid) and lives(child), p.args
finally:
    for p, child in gone + stay:
        module["kill"](child); p.kill(); p.wait()
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_StopLetsAStartedContainerFinish(t *testing.T) {
	out := runComposePathsHarness(t, `
clock, killed = [0.0], []
label = "-l=com.docker.compose.project=proj"
P = module["Process"]
up = ["nerdctl", "compose", "-p", "proj", "up"]
table = {1: P(0, 1, "1", ["init"]), 10: P(1, 9, "5", up), 11: P(10, 9, "6", ["nerdctl", "run", label]), 12: P(10, 9, "7", ["nerdctl", "pull", "x"]), 13: P(10, 9, "8", ["cni"])}
module["processes"] = lambda: {pid: p for pid, p in table.items() if pid != 11 or clock[0] < 3}
def kill(pid):
    killed.append((pid, clock[0] > module["GRACE"]))
    table.pop(pid, None)
    for child, p in list(table.items()):
        if p.parent == pid:
            table[child] = p._replace(parent=1)
    if pid == 10:
        table[13] = P(1, 13, "9", ["another", "process"])
        table[14] = P(1, 9, "9", ["/usr/local/bin/nerdctl", "rm", "-f", "x"])
module["kill"] = kill
class Clock:
    monotonic = staticmethod(lambda: clock[0])
    sleep = staticmethod(lambda s: clock.__setitem__(0, clock[0] + s))
module["time"] = Clock
module["stop"]("proj")
assert killed[0] == (10, False) and sorted(killed[1:]) == [(12, True), (14, True)], killed

table[10] = P(1, 9, "8", up)
module["kill"] = lambda pid: None
try:
    module["stop"]("proj")
    print("gave up silently")
except SystemExit as err:
    print(err)
`)
	require.Equal(t, "still running: [10]", out)
}

func TestComposePathsProgram_FirstStartsInstallOneAtATime(t *testing.T) {
	out := runComposePathsHarness(t, `
active, most = 0, 0
def install_files(program):
    global active, most
    active += 1; most = max(most, active)
    time.sleep(0.05)
    active -= 1
module["install_files"] = install_files
threads = [threading.Thread(target=module["install"], args=("x",)) for _ in range(4)]
[t.start() for t in threads]; [t.join() for t in threads]
print(most)
`)
	require.Equal(t, "1", out)
}

func TestComposePathsProgram_ALastStepThatBecomesALinkIsNotFollowed(t *testing.T) {
	out := runComposePathsHarness(t, `
real = os.path.realpath
def swapped(path):
    found = real(path)
    if path == ws + "/./data":
        os.rename(ws + "/data", ws + "/held"); os.symlink(outside, ws + "/data")
    return found
os.path.realpath = swapped
try:
    module["walk"](ws, "./data", False)
    print("opened a link")
except module["Moved"]:
    print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_RestoreSurvivesABadProject(t *testing.T) {
	out := runComposePathsHarness(t, `
for project in ("a", "b", "c"):
    module["up"](project, ws, ["./data"], [])
with open(module["RECORDS"] + "/b.json", "w") as record:
    record.write("not json")
open(module["RECORDS"] + "/a.json.new", "w").close()
for i in range(1500):
    os.symlink("l%d" % (i + 1), ws + "/l%d" % i)
bad = module["up"]("deep", ws, ["./l0"], [])
if bad["failed"]:
    assert "safely" in bad["failed"][0], bad
else:
    assert mounts[bad["binds"]["./l0"]] == ws + "/l1500", mounts
    module["drop"]("deep")
mounts.clear()
refresh = module["refresh"]
def broken(project, used=()):
    if project == "a":
        raise OSError("broken")
    return refresh(project, used)
module["refresh"] = broken
sys.stderr = open(os.devnull, "w")
assert module["restore_all"]()["failed"] == ["a: broken"]
assert len(mounts) == 1, mounts
print("ok")
`)
	require.Equal(t, "ok", out)
}

func TestComposePathsProgram_InstallsTheRestoreOnce(t *testing.T) {
	out := runComposePathsHarness(t, `
module["PROGRAM"], module["UNIT"] = top + "/etc/p.py", top + "/unit/x.service"
calls = []
module["subprocess"].run = lambda args, **_: calls.append(args)
module["install"]("one"); module["install"]("two"); module["install"]("two")
assert open(top + "/etc/p.py").read() == "two"
assert "Before=containerd.service" in open(top + "/unit/x.service").read()
assert ["systemctl", "enable", "x.service"] in calls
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
                while os.path.lexists(ws + "/held"):
                    try:
                        if os.path.lexists(real):
                            os.rename(real, ws + "/junk%d" % time.monotonic_ns())
                        os.rename(ws + "/held", real)
                    except OSError:
                        pass
before = os.stat(outside).st_mtime_ns, sorted(os.listdir(top)), os.stat(top).st_ino
secret, away = os.stat(outside).st_ino, os.stat(top).st_ino
thread = threading.Thread(target=swap); thread.start()
opened = refused = 0
sys.setswitchinterval(0.0005)
end = time.time() + 3
try:
    while time.time() < end or (swaps <= 50 and time.time() < end + 30):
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
assert min(opened, swaps) > 50, (opened, refused, swaps)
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
	doc := parseComposeDoc(t, "services: {db: {image: x, volumes: ['./data:/d'], env_file: [db.env, {path: o.env, required: false}]}}\n")
	for name, tc := range map[string]struct{ out, want string }{
		"safe":         {`bubble-compose-paths {"binds":{"./data":"/p/d"},"envs":{".env":"/e/.env","db.env":"/e/db","o.env":"/e/o"}}`, ""},
		"escaped":      {`bubble-compose-paths {"escaped":["./data"]}`, "./data → leads outside"},
		"failed":       {`bubble-compose-paths {"failed":["./data → kept changing"]}`, "kept changing"},
		"not covered":  {`bubble-compose-paths {"envs":{".env":"/e/.env"}}`, "no safe path"},
		"noise":        {"hello", "could not read"},
		"wrong folder": {`bubble-compose-paths {"unmounted":["/run/bubble/pins/proj/binds/1"]}`, "may see an empty folder in place of one they mount: db"},
		"no env file":  {`bubble-compose-paths {"missing":[".env","db.env"]}`, "env_file db.env → is not a file"},
		"no optional":  {`bubble-compose-paths {"binds":{"./data":"/p/d"},"envs":{".env":"/e/.env","db.env":"/e/db","o.env":"/e/o"},"missing":[".env","o.env"]}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
				joined := strings.Join(args, " ")
				if strings.Contains(joined, "nerdctl ps") {
					return []byte("abc\n"), nil, nil
				}
				if strings.Contains(joined, "nerdctl inspect") {
					return []byte(`[{"ID":"abc","Labels":{"com.docker.compose.service":"db"},"Spec":{"mounts":[{"source":"/run/bubble/pins/proj/binds/1"}]}}]`), nil, nil
				}
				require.Equal(t, []string{"sudo", "/usr/bin/python3", "-I", "-c", composePathsProgram}, args[:5])
				var request composePathsRequest
				require.NoError(t, json.Unmarshal([]byte(args[5]), &request))
				require.Equal(t, composePathsRequest{Action: "up", Project: "proj", Workspace: "/h/ws", Binds: []string{"./data"}, Envs: []string{".env", "db.env", "o.env"}, Used: []string{"/run/bubble/pins/proj/binds/1"}}, request)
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

func TestSettlePinnedPaths(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	unmounted := ""
	runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "nerdctl ps"):
			return []byte("abc\n"), nil, nil
		case strings.Contains(joined, "nerdctl inspect"):
			return []byte(`[{"ID":"abc","Labels":{"com.docker.compose.service":"db"},"Spec":{"mounts":[{"source":"/run/bubble/pins/proj/binds/1"},{"source":"/run/bubble/pins/proj-2/binds/2"},{"source":"/ws"}]}}]`), nil, nil
		}
		require.Contains(t, joined, `"action":"settle","project":"proj","binds":null,"envs":null,"used":["/run/bubble/pins/proj/binds/1"]`)
		return []byte("bubble-compose-paths {\"unmounted\":[" + unmounted + "]}\n"), nil, nil
	}
	require.NoError(t, settlePinnedPaths("vm", "proj"))
	unmounted = `"/run/bubble/pins/proj/binds/1"`
	err := settlePinnedPaths("vm", "proj")
	require.ErrorContains(t, err, "in place of one they mount: db")
	require.ErrorContains(t, err, "Run `bubble compose down`, then `bubble compose up`")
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

func TestRequiredEnvFiles(t *testing.T) {
	doc := parseComposeDoc(t, "services: {a: {image: x, env_file: [{path: a, required: false}, {path: b, required: False}, {path: c, required: FALSE}, {path: d, required: true}, {path: e}, f]}}\n")
	require.Equal(t, map[string]bool{"d": true, "e": true, "f": true}, requiredEnvFiles(doc))
}

func TestRefreshPinnedPaths_ReportsFoldersThatAreNotMounted(t *testing.T) {
	orig := runShellOutput
	t.Cleanup(func() { runShellOutput = orig })
	cfg := testConfig(t)
	target := composePinsDir + network.ComposeProject(cfg.Name) + "/binds/1"
	for answer, want := range map[string]string{
		`{}`:                               "",
		`{"unmounted":["` + target + `"]}`: "may see an empty folder in place of one they mount: db",
		`{"lost":["` + target + `"]}`:      "can no longer renew the folders that these compose services mount: db",
	} {
		runShellOutput = func(_ string, args ...string) ([]byte, []byte, error) {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "echo $HOME"):
				return []byte("/home/testuser\n"), nil, nil
			case strings.Contains(joined, "nerdctl ps"):
				return []byte("abc\n"), nil, nil
			case strings.Contains(joined, "nerdctl inspect"):
				return []byte(`[{"ID":"abc","Labels":{"com.docker.compose.service":"db"},"Spec":{"mounts":[{"source":"` + target + `"}]}}]`), nil, nil
			}
			require.Contains(t, joined, `"action":"refresh"`)
			require.Contains(t, joined, `"used":["`+target+`"]`)
			return []byte("bubble-compose-paths " + answer + "\n"), nil, nil
		}
		err := refreshPinnedPaths(cfg.Name, cfg)
		if want == "" {
			require.NoError(t, err)
			continue
		}
		require.ErrorContains(t, err, want)
	}
}
