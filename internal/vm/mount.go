package vm

import (
	"fmt"
	"path"
	"strings"

	"bubble/internal/config"
	"bubble/internal/preset"
)

type Entry struct {
	Path       string
	Permission int
	Owner      string
}

type MountFile struct {
	ContainerEntry Entry
	VMPath         string
	InitContent    []byte
}

type MountDirectory struct {
	ContainerEntry Entry
	VMPath         string
}

type MountSet struct {
	Files       []MountFile
	Directories []MountDirectory
	// Root is the directory bubble established itself and can therefore vouch
	// for — "/home/<run-user>", the containment root every preset path is
	// validated against (D-33). Every VMPath below it gets a symlink guard on
	// each of its own components rather than on the leaf alone; see ToScript.
	//
	// Empty means "no vouched root", and then only the immediate parent is
	// guarded. Walking to "/" instead would guard directories bubble does not
	// own and that are legitimately symlinks on real hosts — macOS's /var and
	// /tmp are both symlinks into /private.
	Root string
}

func (ms *MountSet) AddFile(path string, vmPath string, permission int, owner string, content []byte) {
	ms.Files = append(ms.Files, MountFile{
		ContainerEntry: Entry{
			Path:       path,
			Permission: permission,
			Owner:      owner,
		},
		VMPath:      vmPath,
		InitContent: content,
	})
}

func (ms *MountSet) AddDirectory(path string, vmPath string, permission int, owner string) {
	ms.Directories = append(ms.Directories, MountDirectory{
		ContainerEntry: Entry{
			Path:       path,
			Permission: permission,
			Owner:      owner,
		},
		VMPath: vmPath,
	})
}

// shellSingleQuote renders s as a single POSIX shell word that the shell will
// not expand. Go's quoted-string verb emits a DOUBLE-quoted literal, inside
// which the shell still expands $, backticks and backslashes — and this script
// runs as
// `sudo sh -c` inside the VM, so an expansion there is root code execution
// (T-19-01).
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// symlinkGuard refuses to proceed when the already-quoted path q is a symlink.
//
// It is honestly a check-then-use pair with the mkdir or redirect that follows,
// not an atomic operation: `[ -L p ]` and the next syscall are two separate
// syscalls and nothing here closes the window between them. It raises the cost
// of planting a symlink under a root process; it does not make it impossible.
func symlinkGuard(q string) string {
	return fmt.Sprintf("if [ -L %s ]; then echo 'bubble: refusing to follow symlink' %s >&2; exit 1; fi\n", q, q)
}

// kindGuard refuses to proceed when the already-quoted path q exists as
// something other than the kind this mount declares, and says why.
//
// CheckMountPathConflicts reasons only about the CURRENT selection, but the VM
// side is persistent state, so the same collision also arrives across time and
// nothing covered that door. Launch 1 with a preset declaring `.x` as a dir
// creates the directory; launch 2 with a different preset declaring `.x` as a
// file emits `if [ ! -f '/home/u/.x' ]` — false for a directory — so the seed
// redirect ran against a directory, failed with "Is a directory", and `set -e`
// turned it into `Failed to prepare sandbox credential paths` with nothing
// naming the cause. The reverse fails the same way at `mkdir: File exists`.
// Swapping between two agent presets that both want `.config/<tool>` is the
// ordinary way to hit this.
//
// test is the `[` predicate for the wanted kind (-d or -f); want and blame are
// fixed English, never interpolated data.
func kindGuard(q, test, want, blame string) string {
	return fmt.Sprintf(
		"if [ -e %s ] && [ ! %s %s ]; then echo 'bubble: error: a preset declares' %s 'as %s, but it already exists as %s.' 'Remove it inside the VM, or drop the preset that claims it.' >&2; exit 1; fi\n",
		q, test, q, q, want, blame)
}

// ancestorsToCreate lists the directories that must exist before p can be
// created, shallowest first, so each gets its own guard before anything creates
// or descends into it.
//
// `[ -L p ]` tests only the FINAL component, so guarding the leaf alone leaves
// every ancestor unchecked — and `mkdir -p` will happily follow a symlinked one.
// That is not a hypothetical shape: `.config/cursor` ships in cursor-agent.yaml,
// and every shared-mode path carries `credentials/<project>/` that no mount
// declares. See MountSet.Root for why the walk stops at the root instead of "/".
func ancestorsToCreate(root, p string) []string {
	parent := path.Dir(p)
	if parent == p || parent == "." || parent == "/" {
		return nil
	}
	root = strings.TrimSuffix(root, "/")
	if root != "" && parent == root {
		// The vouched root itself. bubble's own VM provisioning created it and
		// the run contract probe already requires it to exist and be writable.
		return nil
	}
	if root == "" || !strings.HasPrefix(parent, root+"/") {
		return []string{parent}
	}

	var out []string
	cur := root
	for _, seg := range strings.Split(strings.TrimPrefix(parent, root+"/"), "/") {
		cur += "/" + seg
		out = append(out, cur)
	}
	return out
}

// ancestorScript guards and creates every ancestor of p, shallowest first.
//
// The ancestors deliberately get no `-m`: only the leaf is chown'd to the run
// user, so an ancestor must keep the traversable default mode `mkdir -p` gave it
// implicitly before this function existed. Narrowing it here would lock the run
// user out of its own credential paths.
//
// emitted records the ancestors already guarded and created earlier in the SAME
// script, so the walk is not repeated per mount. Skipping a repeat is safe
// because the script runs under `set -e`: reaching a later mount at all means
// that ancestor's guard passed and its mkdir succeeded. Without the memo a
// shared-mode `--preset claude-code --preset cursor-agent` emits the guard and
// mkdir for /home/<u>/credentials and /home/<u>/credentials/<project> four times
// each — once per mount. Correct, but unreadable in a failure transcript, which
// is the only place anyone ever looks at this script.
func (ms *MountSet) ancestorScript(p string, emitted map[string]bool) string {
	var b strings.Builder
	for _, dir := range ancestorsToCreate(ms.Root, p) {
		if emitted[dir] {
			continue
		}
		emitted[dir] = true
		q := shellSingleQuote(dir)
		b.WriteString(symlinkGuard(q))
		b.WriteString(fmt.Sprintf("mkdir -p %s\n", q))
	}
	return b.String()
}

// ToScript renders the VM-side provisioning script. Every path it touches is
// the VM path, never the container path: the two are equal today but plan 19-05
// makes them diverge, and creating the container path in the VM would silently
// break every credential bind.
//
// The two chown spellings differ on purpose. A DIRECTORY mount gets `chown -R`
// and no `-h`: with `-R`, POSIX makes `-P` the default and GNU coreutils
// documents the same, so the recursion neither traverses nor dereferences a
// symlink it meets — verified empirically against coreutils before leaving the
// flag off. A FILE mount gets `chown -h` and no `-R`, because `-R` on a path
// that has become a directory (see kindGuard) would silently chown a whole tree,
// and plain `chown` without `-R` DOES dereference. Do not swap either.
func (ms *MountSet) ToScript() string {
	script := "set -e\n"
	emitted := map[string]bool{}
	for _, dir := range ms.Directories {
		q := shellSingleQuote(dir.VMPath)
		script += ms.ancestorScript(dir.VMPath, emitted)
		script += symlinkGuard(q)
		script += kindGuard(q, "-d", "a directory", "something else")
		script += fmt.Sprintf("mkdir -p -m %04o %s\n", dir.ContainerEntry.Permission, q)
		// `-m` binds only when mkdir actually creates the directory, so on every
		// launch after the first it is a no-op and the declared mode never
		// applies. The `-m` stays because it closes the window in which a fresh
		// credential directory would sit at the umask default; this chmod is what
		// makes the declared mode converge on a path that already exists.
		script += fmt.Sprintf("chmod %04o %s\n", dir.ContainerEntry.Permission, q)
		if dir.ContainerEntry.Owner != "" {
			script += fmt.Sprintf("chown -R %s %s\n", shellSingleQuote(dir.ContainerEntry.Owner), q)
		}
	}
	for _, file := range ms.Files {
		q := shellSingleQuote(file.VMPath)
		// The directory loop's mkdir -p is not a substitute for this one. A file
		// mount's parent is created here or by nobody: a nested path
		// (.config/gh/hosts.yml), or any file mount in shared mode — where
		// presetVMPathFor interposes /credentials/<project>/ — has a parent no
		// dir mount declares, the redirect below then fails with "Directory
		// nonexistent", and `set -e` turns that into a failed launch. The two
		// built-ins survive today only because `.claude` (dir) happens to be
		// emitted before `.claude.json` (file).
		script += ms.ancestorScript(file.VMPath, emitted)
		script += symlinkGuard(q)
		script += kindGuard(q, "-f", "a regular file", "a directory or another non-file")
		script += fmt.Sprintf("if [ ! -f %s ]; then printf '%%s' %s > %s; fi\n",
			q, shellSingleQuote(string(file.InitContent)), q)
		// Outside the create branch: inside it, a seed file that already existed —
		// every launch after the first, and every sandbox whose .claude.json
		// predates this phase — kept whatever mode it happened to have and the
		// declared "0600" never applied.
		script += fmt.Sprintf("chmod %04o %s\n", file.ContainerEntry.Permission, q)
		if file.ContainerEntry.Owner != "" {
			// No `-R` here, and `-h` instead. This path is a single file by
			// declaration, and CheckMountPathConflicts shows it can legitimately
			// BE a directory on a sandbox whose earlier selection claimed it as
			// one — at which point `-R` silently turns "chown this file" into
			// "chown this whole tree". `-h` is what keeps dropping `-R` safe: plain
			// chown dereferences, and while symlinkGuard has already refused a
			// symlink here, that check and this use are two syscalls apart.
			script += fmt.Sprintf("chown -h %s %s\n", shellSingleQuote(file.ContainerEntry.Owner), q)
		}
	}
	return script
}

func MountSetFor(vmName string, cfg config.Config) (MountSet, error) {
	if len(cfg.Presets) == 0 {
		return MountSet{}, nil
	}

	if err := preset.ValidateRunUser(cfg.ContainerdUser); err != nil {
		return MountSet{}, err
	}

	if sharedMode(vmName, cfg) {
		if err := preset.ValidateSandboxName(cfg.Name); err != nil {
			return MountSet{}, err
		}
	}

	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return MountSet{}, err
	}
	owner := uid + ":" + gid
	home := "/home/" + cfg.ContainerdUser

	if err := preset.CheckMountPathConflicts(cfg.Presets); err != nil {
		return MountSet{}, err
	}

	ms := MountSet{Root: home}
	for _, p := range cfg.Presets {
		if err := preset.Validate(p, cfg.ContainerdUser); err != nil {
			return MountSet{}, err
		}
		for _, m := range p.Mounts {
			mode, modeErr := m.ParsedMode()
			if modeErr != nil {
				return MountSet{}, fmt.Errorf("bubble: error: preset '%s': %w", p.SourceRef(), modeErr)
			}
			containerPath := home + "/" + m.Path
			// The container path is fixed so the agent finds its config where
			// it always was; only the VM-side source is project-scoped (D-20).
			vmPath := presetVMPathFor(vmName, cfg, m.Path)
			switch m.Kind {
			case "dir":
				ms.AddDirectory(containerPath, vmPath, mode, owner)
			case "file":
				ms.AddFile(containerPath, vmPath, mode, owner, []byte(m.Init))
			default:
				return MountSet{}, fmt.Errorf("bubble: error: preset '%s' mount '%s' has unknown kind '%s' (want dir or file)", p.SourceRef(), m.Path, m.Kind)
			}
		}
	}
	return ms, nil
}
