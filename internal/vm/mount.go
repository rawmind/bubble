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

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func symlinkGuard(q string) string {
	return fmt.Sprintf("if [ -L %s ]; then echo 'bubble: refusing to follow symlink' %s >&2; exit 1; fi\n", q, q)
}

func kindGuard(q, test, want, blame string) string {
	return fmt.Sprintf(
		"if [ -e %s ] && [ ! %s %s ]; then echo 'bubble: error: a preset declares' %s 'as %s, but it already exists as %s.' 'Remove it inside the VM, or drop the preset that claims it.' >&2; exit 1; fi\n",
		q, test, q, q, want, blame)
}

func ancestorsToCreate(root, p string) []string {
	parent := path.Dir(p)
	if parent == p || parent == "." || parent == "/" {
		return nil
	}
	root = strings.TrimSuffix(root, "/")
	if root != "" && parent == root {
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

func (ms *MountSet) ToScript() string {
	script := "set -e\n"
	emitted := map[string]bool{}
	for _, dir := range ms.Directories {
		q := shellSingleQuote(dir.VMPath)
		script += ms.ancestorScript(dir.VMPath, emitted)
		script += symlinkGuard(q)
		script += kindGuard(q, "-d", "a directory", "something else")
		script += fmt.Sprintf("mkdir -p -m %04o %s\n", dir.ContainerEntry.Permission, q)
		script += fmt.Sprintf("chmod %04o %s\n", dir.ContainerEntry.Permission, q)
		if dir.ContainerEntry.Owner != "" {
			script += fmt.Sprintf("chown -R %s %s\n", shellSingleQuote(dir.ContainerEntry.Owner), q)
		}
	}
	for _, file := range ms.Files {
		q := shellSingleQuote(file.VMPath)
		script += ms.ancestorScript(file.VMPath, emitted)
		script += symlinkGuard(q)
		script += kindGuard(q, "-f", "a regular file", "a directory or another non-file")
		script += fmt.Sprintf("if [ ! -f %s ]; then printf '%%s' %s > %s; fi\n",
			q, shellSingleQuote(string(file.InitContent)), q)
		script += fmt.Sprintf("chmod %04o %s\n", file.ContainerEntry.Permission, q)
		if file.ContainerEntry.Owner != "" {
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

	if cfg.IsShared(vmName) {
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
			vmPath := cfg.PresetPath(vmName, m.Path)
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
