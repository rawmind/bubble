package vm

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/preset"
	"bubble/internal/subprocess"
)

func copyPresetFiles(name string, cfg config.Config, files []preset.HostFile) error {
	if len(files) == 0 {
		return nil
	}
	uid, gid, err := readRunUserIDs(cfg)
	if err != nil {
		return err
	}
	archive, err := presetFilesArchive(files, uid, gid)
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Fprintf(os.Stderr, "bubble: preset %s: copying %s from your Mac into the sandbox\n", f.Preset, strconv.Quote(f.From))
	}
	if out, err := runShellInput(name, archive, "sudo", "sh", "-c", presetCopyScript(name, cfg, files)); err != nil {
		return subprocess.WrapExitError("Failed to copy the preset files into the sandbox", out, err)
	}
	return nil
}

func presetFilesArchive(files []preset.HostFile, uid, gid string) ([]byte, error) {
	u, err := strconv.Atoi(uid)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: unexpected sandbox user id %q", uid)
	}
	g, err := strconv.Atoi(gid)
	if err != nil {
		return nil, fmt.Errorf("bubble: error: unexpected sandbox group id %q", gid)
	}
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for i, f := range files {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: strconv.Itoa(i), Mode: 0o600, Size: int64(len(f.Data)), Uid: u, Gid: g}); err != nil {
			return nil, err
		}
		if _, err := w.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func presetCopyScript(name string, cfg config.Config, files []preset.HostFile) string {
	var b strings.Builder
	b.WriteString("set -e\nstage=$(mktemp -d /var/tmp/bubble-copy.XXXXXX)\ntrap 'rm -rf \"$stage\"' EXIT\n")
	b.WriteString("tar -C \"$stage\" --numeric-owner -xpf -\n")
	for i, f := range files {
		dir := shellSingleQuote(cfg.PresetPath(name, path.Dir(f.To)))
		target := shellSingleQuote("./" + path.Base(f.To))
		fmt.Fprintf(&b, "cd %s\n[ \"$(pwd -P)\" = %s ] || { echo 'bubble: refusing to follow symlink' %s >&2; exit 1; }\n", dir, dir, dir)
		fmt.Fprintf(&b, "[ ! -d %s ] || [ -L %s ] || rm -rf %s\n", target, target, target)
		fmt.Fprintf(&b, "mv -fT \"$stage/%d\" %s\n", i, target)
	}
	return b.String()
}
