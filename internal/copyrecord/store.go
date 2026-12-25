package copyrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func removeCopyRecordMeta(dir string) error {
	if err := os.Remove(filepath.Join(dir, copyRecordFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("bubble: error: could not remove the old copy record: %w", err)
	}
	return nil
}

func encodeNames(names []string) []byte {
	var b bytes.Buffer
	for _, n := range names {
		b.WriteString(n)
		b.WriteByte(0)
	}
	return b.Bytes()
}

func hostGlobalExcludes(source string) ([]byte, error) {
	if out, err := runHostRepoGit(source, "config", "--path", "--get", "core.excludesFile"); err == nil {
		if p := strings.TrimSpace(string(out)); p != "" {
			if !filepath.IsAbs(p) {
				p = filepath.Join(source, p)
			}
			return readOptionalFile(p)
		}
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil
		}
		base = filepath.Join(home, ".config")
	}
	return readOptionalFile(filepath.Join(base, "git", "ignore"))
}

func writeCopyRecord(dir string, ignoreRules []string, host hostFiles, snap snapshotResult, probe probeResult) error {
	if err := writeFileAtomic(filepath.Join(dir, "excludes"), host.excludes); err != nil {
		return fmt.Errorf("bubble: error: could not write the copy record: %w", err)
	}
	var dirs []string
	for _, e := range probe.visible {
		if e.kind == 'd' {
			dirs = append(dirs, e.name)
		}
	}
	if err := writeFileAtomic(filepath.Join(dir, dirsFile), encodeNames(dirs)); err != nil {
		return fmt.Errorf("bubble: error: could not write the copy record: %w", err)
	}
	meta := copyRecordMeta{
		Version:      copyRecordVersion,
		Tree:         snap.tree,
		ObjectFormat: host.objectFormat,
		Git:          host.git,
		HostCommit:   host.commit,
		BubbleIgnore: append([]string{}, ignoreRules...),
		Time:         copyRecordNow().UTC().Format(time.RFC3339Nano),
		Prefix:       host.prefix,
		Above:        host.above,
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, copyRecordFile), append(data, '\n')); err != nil {
		return fmt.Errorf("bubble: error: could not write the copy record: %w", err)
	}
	return nil
}

func writeFileAtomic(p string, data []byte) error {
	return writeAtomicFrom(p, bytes.NewReader(data))
}

func writeAtomicFrom(p string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".tmp-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, p)
}
