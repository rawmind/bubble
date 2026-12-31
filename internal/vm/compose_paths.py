import ctypes
import errno
import fcntl
import hashlib
import json
import os
import re
import shutil
import signal
import stat
import subprocess
import sys
import time

PINS = "/run/bubble/pins"
RECORDS = "/var/lib/bubble/compose"
PROGRAM = "/etc/bubble/compose-paths.py"
UNIT = "/etc/systemd/system/bubble-compose-paths.service"
UNIT_TEXT = """[Unit]
Description=Folders that bubble compose services mount
After=local-fs.target
Before=containerd.service

[Service]
Type=oneshot
TimeoutStartSec=60
ExecStart=/usr/bin/python3 -I %s '{"action": "restore"}'

[Install]
WantedBy=multi-user.target
""" % PROGRAM
PROJECT = re.compile(r"[a-z0-9][a-z0-9_-]*")
UNSAFE = " → could not be opened safely: it kept changing, or a part of it is not a folder"
MAX_ENV = 1 << 20
GRACE = 10
MS_BIND = 4096
MNT_DETACH = 2


class Escapes(Exception):
    pass


class Moved(Exception):
    pass


def walk(workspace, path, create):
    base = os.path.realpath(workspace)
    try:
        real = os.path.realpath(os.path.join(base, path))
    except (OSError, RecursionError) as err:
        raise Moved(path) from err
    if real != base and not real.startswith(base + "/"):
        raise Escapes(path)
    fd = os.open(base, os.O_PATH | os.O_DIRECTORY | os.O_NOFOLLOW)
    parts = [] if real == base else os.path.relpath(real, base).split("/")
    try:
        for i, part in enumerate(parts):
            flags = os.O_PATH | os.O_NOFOLLOW
            if i < len(parts) - 1:
                flags |= os.O_DIRECTORY
            try:
                step = os.open(part, flags, dir_fd=fd)
            except FileNotFoundError:
                if not create:
                    raise
                os.mkdir(part, 0o755, dir_fd=fd)
                step = os.open(part, flags, dir_fd=fd)
            os.close(fd)
            fd = step
        if stat.S_ISLNK(os.fstat(fd).st_mode):
            raise Moved(path)
        return fd
    except BaseException:
        os.close(fd)
        raise


def open_inside(workspace, path, create=False):
    for _ in range(20):
        try:
            return walk(workspace, path, create)
        except (Moved, NotADirectoryError, FileExistsError):
            continue
    raise Moved(path)


def is_mounted(target):
    with open("/proc/self/mountinfo") as mounts:
        return any(line.split(" ")[4] == target for line in mounts)


def libc_call(result):
    if result != 0:
        code = ctypes.get_errno()
        raise OSError(code, os.strerror(code))


def bind_mount(fd, target):
    libc = ctypes.CDLL(None, use_errno=True)
    source = b"/proc/self/fd/%d" % fd
    libc_call(libc.mount(source, target.encode(), None, ctypes.c_ulong(MS_BIND), None))


def unmount(target):
    libc = ctypes.CDLL(None, use_errno=True)
    while is_mounted(target):
        libc_call(libc.umount2(target.encode(), MNT_DETACH))


def remove_target(target):
    unmount(target)
    try:
        os.rmdir(target)
    except NotADirectoryError:
        os.unlink(target)
    except FileNotFoundError:
        pass
    except OSError as err:
        if err.errno != errno.ENOTEMPTY:
            raise
        lost = os.path.join(os.path.dirname(os.path.dirname(target)), "lost")
        os.makedirs(lost, 0o700, exist_ok=True)
        os.rename(target, os.path.join(lost, str(time.monotonic_ns())))


def pin(fd, target):
    want = os.fstat(fd)
    if not stat.S_ISDIR(want.st_mode) and not stat.S_ISREG(want.st_mode):
        raise ValueError("is neither a folder nor a regular file")
    if is_mounted(target):
        have = os.stat(target)
        if (have.st_dev, have.st_ino) == (want.st_dev, want.st_ino):
            return
    remove_target(target)
    os.makedirs(os.path.dirname(target), 0o755, exist_ok=True)
    if stat.S_ISDIR(want.st_mode):
        os.mkdir(target, 0o755)
    else:
        os.close(os.open(target, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
    try:
        bind_mount(fd, target)
    except OSError:
        remove_target(target)
        raise


def pin_path(project, path):
    return os.path.join(PINS, project, "binds", hashlib.sha256(path.encode()).hexdigest()[:16])


def env_path(project, path):
    if path == ".env":
        return os.path.join(PINS, project, "env", ".env")
    name = re.sub(r"[^A-Za-z0-9._-]", "_", os.path.basename(path))[-64:]
    return os.path.join(PINS, project, "env", hashlib.sha256(path.encode()).hexdigest()[:16] + "-" + name)


def write_private(target, data):
    os.makedirs(os.path.dirname(target), 0o700, exist_ok=True)
    with open(os.open(target + ".new", os.O_CREAT | os.O_TRUNC | os.O_WRONLY, 0o600), "wb") as out:
        out.write(data)
        out.flush()
        os.fsync(out.fileno())
    os.replace(target + ".new", target)


def copy_env(workspace, path, target):
    try:
        os.unlink(target)
    except FileNotFoundError:
        pass
    try:
        fd = open_inside(workspace, path)
    except FileNotFoundError:
        return False
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            return False
        with open("/proc/self/fd/%d" % fd, "rb") as source:
            data = source.read(MAX_ENV + 1)
    finally:
        os.close(fd)
    if len(data) > MAX_ENV:
        raise ValueError("is larger than 1 MiB")
    write_private(target, data)
    return True


def record_path(project):
    return os.path.join(RECORDS, project + ".json")


def read_record(project):
    try:
        with open(record_path(project)) as record:
            saved = json.load(record)
        return {"workspace": str(saved["workspace"]), "binds": [str(path) for path in saved["binds"]]}
    except FileNotFoundError:
        pass
    except (ValueError, KeyError, TypeError) as err:
        print("the record of %s cannot be read: %s" % (project, err), file=sys.stderr)
    return {"workspace": "", "binds": []}


def write_record(project, workspace, binds):
    record = {"workspace": workspace, "binds": sorted(binds)}
    write_private(record_path(project), json.dumps(record).encode())


def pin_bind(project, workspace, path, create):
    fd = open_inside(workspace, path, create)
    try:
        pin(fd, pin_path(project, path))
    finally:
        os.close(fd)


def unmounted(targets):
    return [target for target in targets if os.path.lexists(target) and not is_mounted(target)]


def up(project, workspace, binds, envs, used=()):
    answer = {"binds": {}, "envs": {}, "missing": [], "escaped": [], "failed": [], "unmounted": []}
    answer["unmounted"] = unmounted(used)
    if answer["unmounted"]:
        return answer
    os.makedirs(os.path.dirname(env_path(project, ".env")), 0o700, exist_ok=True)
    for path in envs:
        target = env_path(project, path)
        try:
            if not copy_env(workspace, path, target):
                answer["missing"].append(path)
            answer["envs"][path] = target
        except Escapes:
            answer["escaped"].append(path)
        except Moved:
            answer["failed"].append(path + UNSAFE)
        except (OSError, ValueError) as err:
            answer["failed"].append("%s → %s" % (path, err))
    for path in binds:
        if os.path.normpath(path) == ".":
            answer["binds"][path] = os.path.realpath(workspace)
            continue
        try:
            pin_bind(project, workspace, path, True)
            answer["binds"][path] = pin_path(project, path)
        except Escapes:
            answer["escaped"].append(path)
        except Moved:
            answer["failed"].append(path + UNSAFE)
        except (OSError, ValueError) as err:
            answer["failed"].append("%s → %s" % (path, err))
    pinned = [p for p in answer["binds"] if os.path.normpath(p) != "."]
    kept = read_record(project)["binds"]
    write_record(project, workspace, set(pinned) | set(kept))
    return answer


def refresh(project, used=()):
    answer = {"escaped": [], "failed": [], "kept": [], "unmounted": [], "lost": []}
    answer["unmounted"] = unmounted(used)
    if answer["unmounted"]:
        return answer
    record = read_record(project)
    for path in record["binds"]:
        try:
            pin_bind(project, record["workspace"], path, False)
            continue
        except FileNotFoundError:
            problem = path + " → is missing in the sandbox"
        except Escapes:
            problem = path + " → now leads outside the workspace"
        except Moved:
            problem = path + UNSAFE
        except (OSError, ValueError) as err:
            problem = "%s → %s" % (path, err)
        answer["kept" if is_mounted(pin_path(project, path)) else "failed"].append(problem)
    answer["lost"] = [target for target in used if not is_mounted(target)]
    return answer


def settle(project, used):
    record = read_record(project)
    kept = []
    for path in record["binds"]:
        target = pin_path(project, path)
        if target not in used:
            remove_target(target)
            continue
        kept.append(path)
    write_record(project, record["workspace"], kept)
    return {"unmounted": unmounted(used)}


def drop(project):
    folder = os.path.join(PINS, project, "binds")
    for name in os.listdir(folder) if os.path.isdir(folder) else []:
        remove_target(os.path.join(folder, name))
    if os.path.isdir(folder):
        os.rmdir(folder)
    shutil.rmtree(os.path.join(PINS, project), ignore_errors=True)
    try:
        os.unlink(record_path(project))
    except FileNotFoundError:
        pass
    return {}


def processes():
    found = {}
    for name in os.listdir("/proc"):
        if not name.isdigit():
            continue
        try:
            with open("/proc/%s/cmdline" % name, "rb") as cmdline:
                argv = cmdline.read().decode(errors="replace").split("\0")[:-1]
            with open("/proc/%s/stat" % name) as status:
                fields = status.read().rpartition(")")[2].split()
        except OSError:
            continue
        if fields[0] not in ("Z", "X"):
            found[int(name)] = (int(fields[1]), fields[19], argv)
    return found


def changes_stack(argv, project):
    if len(argv) < 4 or os.path.basename(argv[0]) != "nerdctl":
        return False
    if argv[1] == "run":
        return "-l=com.docker.compose.project=" + project in argv
    if argv[1:4] != ["compose", "-p", project]:
        return False
    rest = argv[4:]
    while rest and rest[0].startswith("-"):
        rest = rest[2:]
    return bool(rest) and rest[0] in ("up", "down", "restart")


def kill(pid):
    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass


def stop(project):
    left = {}
    started = time.monotonic()
    while True:
        running = processes()
        left = {pid: start for pid, start in left.items() if pid in running and running[pid][1] == start}
        for pid, (_, start, argv) in running.items():
            if changes_stack(argv, project):
                left[pid] = start
        grown = True
        while grown:
            children = {pid: p[1] for pid, p in running.items() if p[0] in left and pid not in left}
            left.update(children)
            grown = bool(children)
        if not left:
            return {}
        waited = time.monotonic() - started
        if waited > 2 * GRACE:
            raise SystemExit("still running: %s" % sorted(left))
        for pid in left:
            if running[pid][2][1:2] == ["compose"] or waited > GRACE:
                kill(pid)
        time.sleep(0.1)


def restore_all():
    failed = []
    for name in sorted(os.listdir(RECORDS)) if os.path.isdir(RECORDS) else []:
        if not name.endswith(".json"):
            continue
        project = name[: -len(".json")]
        try:
            failed += [project + ": " + problem for problem in locked(project, lambda: refresh(project))["failed"]]
        except Exception as err:
            failed.append("%s: %s" % (project, err))
    return {"failed": failed}


def install(program):
    os.makedirs(PINS, 0o755, exist_ok=True)
    with open(os.path.join(PINS, ".install"), "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        install_files(program)


def install_files(program):
    wanted = {PROGRAM: program, UNIT: UNIT_TEXT}
    for path, text in wanted.items():
        try:
            with open(path) as current:
                if current.read() == text:
                    continue
        except FileNotFoundError:
            pass
        os.makedirs(os.path.dirname(path), 0o755, exist_ok=True)
        with open(path + ".new", "w") as out:
            out.write(text)
        os.replace(path + ".new", path)
    subprocess.run(["systemctl", "daemon-reload"], check=True, capture_output=True)
    subprocess.run(["systemctl", "enable", os.path.basename(UNIT)], check=True, capture_output=True)


def locked(project, action):
    if not PROJECT.fullmatch(project):
        raise SystemExit("not a compose project name: %r" % project)
    os.makedirs(PINS, 0o755, exist_ok=True)
    with open(os.path.join(PINS, project + ".lock"), "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        return action()


def main():
    os.umask(0o022)
    request = json.loads(sys.argv[1])
    action, project = request["action"], request.get("project", "")
    if action == "up":
        if request["binds"]:
            install(sys.argv[2])
        answer = locked(project, lambda: up(project, request["workspace"], request["binds"] or [], request["envs"] or [], request["used"] or []))
    elif action == "refresh":
        answer = locked(project, lambda: refresh(project, request["used"] or []))
    elif action == "drop":
        answer = locked(project, lambda: drop(project))
    elif action == "settle":
        answer = locked(project, lambda: settle(project, request["used"] or []))
    elif action == "stop":
        answer = locked(project, lambda: stop(project))
    elif action == "restore":
        answer = restore_all()
    else:
        raise SystemExit("unknown action: %r" % action)
    print("bubble-compose-paths " + json.dumps(answer))


if __name__ == "__main__":
    main()
