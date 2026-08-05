package vm

import (
	"bubble/internal/config"
	"fmt"
	"os"
)

type Entry struct {
	Path          string
	Permission    int
	Owner         string
}

type MountFile struct {
	ContainerEntry Entry
	VMPath string
	InitContent	   []byte
}

type MountDirectory struct {
	ContainerEntry Entry
	CreateIfMissing bool
	VMPath string
}

type MountSet struct {
	Files []MountFile
	Directories []MountDirectory
}

func (ms *MountSet) AddFile(path string, vmPath string, permission int, owner string, content []byte) {
	ms.Files = append(ms.Files, MountFile{
		ContainerEntry: Entry{
			Path:       path,
			Permission: permission,
			Owner:      owner,
		},
		VMPath:       vmPath,
		InitContent:  content,
	})
}

func (ms *MountSet) AddDirectory(path string, vmPath string, permission int, owner string, createIfMissing bool) {
	ms.Directories = append(ms.Directories, MountDirectory{
		ContainerEntry: Entry{
			Path:       path,
			Permission: permission,
			Owner:      owner,
		},
		VMPath:          vmPath,
		CreateIfMissing: createIfMissing,
	})
}

func (mf *MountFile) Init() error {
	if err := os.WriteFile(mf.ContainerEntry.Path, mf.InitContent, os.FileMode(mf.ContainerEntry.Permission)); err != nil {
		return fmt.Errorf("bubble: error: failed to write file %q: %w", mf.ContainerEntry.Path, err)
	}
	return nil
}

func (ms *MountSet) ToScript() string {
	script := "set -e\n"
	for _, dir := range ms.Directories {
		script += fmt.Sprintf("mkdir -p -m %04o %q\n", dir.ContainerEntry.Permission, dir.ContainerEntry.Path)
		if dir.ContainerEntry.Owner != "" {
			script += fmt.Sprintf("chown -R %s %q\n", dir.ContainerEntry.Owner, dir.ContainerEntry.Path)
		}
	}
	for _, file := range ms.Files {
		script += fmt.Sprintf(" if [ ! -f %q ]; then printf %q > %q; chmod %04o %q; fi\n", file.ContainerEntry.Path, string(file.InitContent), file.ContainerEntry.Path, file.ContainerEntry.Permission, file.ContainerEntry.Path)
		if file.ContainerEntry.Owner != "" {
			script += fmt.Sprintf("chown -R %s %q\n", file.ContainerEntry.Owner, file.ContainerEntry.Path)
		}
	}
	return script
}

func (ms *MountSet) Merge(other MountSet) MountSet {
	merged := MountSet{
		Files:       append(ms.Files, other.Files...),
		Directories: append(ms.Directories, other.Directories...),
	}
	return merged
}

func DefaultMountSet(cfg config.Config) (MountSet, error) {
	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return MountSet{}, err
	}
	home := "/home/" + cfg.ContainerdUser
	claudeDir := home + "/.claude"
	cursorDir := home + "/.cursor"
	claudeJSON := home + "/.claude.json"
	cursorConfigDir := home + "/.config/cursor"
	uidGid := uid + ":" + gid
	cursor := MountSet{}
	cursor.AddDirectory(cursorDir, cursorDir, 0o700, uidGid, true)
	cursor.AddDirectory(cursorConfigDir, cursorConfigDir, 0o700, uidGid, true)
	claude := MountSet{}
	claude.AddDirectory(claudeDir, claudeDir, 0o700, uidGid, true)
	claude.AddFile(claudeJSON, claudeJSON, 0o600, uidGid, []byte(`{}`))
	return cursor.Merge(claude), nil
}
		