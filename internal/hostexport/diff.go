package hostexport

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"strings"

	"bubble/internal/copyrecord"
	"bubble/internal/readout"
)

type Change struct {
	Status byte
	Name   string
}

func NameStatus(ws *copyrecord.Workspace, t0, t1 string) ([]Change, error) {
	out, err := ws.Git(nil, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-status", "-z", t0, t1)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("bubble: error: git diff --name-status gave output bubble cannot read")
	}
	changes := make([]Change, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		status := fields[i]
		if len(status) != 1 || strings.IndexByte("AMDT", status[0]) < 0 {
			return nil, fmt.Errorf("bubble: error: git diff reported the change %q for %q, which an export never makes", status, fields[i+1])
		}
		changes = append(changes, Change{Status: status[0], Name: fields[i+1]})
	}
	return changes, nil
}

func newHash(format string) hash.Hash {
	if format == "sha256" {
		return sha256.New()
	}
	return sha1.New()
}

func BlobID(format string, data []byte) string {
	h := newHash(format)
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

var diffFlags = []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--full-index", "--src-prefix=a/", "--dst-prefix=b/"}

type capped struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.exceeded || c.buf.Len()+len(p) > c.limit {
		c.exceeded = true
		return 0, fmt.Errorf("patch too large")
	}
	return c.buf.Write(p)
}

func Diff(ws *copyrecord.Workspace, t0, t1 string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
	defer cancel()
	cmd := ws.Command(ctx, "index", append(append([]string{}, diffFlags...), "--binary", t0, t1)...)
	out := &capped{limit: limit}
	var stderr bytes.Buffer
	cmd.Stdout = out
	cmd.Stderr = &stderr
	err := cmd.Run()
	if out.exceeded {
		return nil, fmt.Errorf("bubble: error: the patch is larger than %d bytes; nothing was written", limit)
	}
	if err != nil {
		return nil, fmt.Errorf("bubble: error: git diff failed: %v: %s", err, readout.Inline(strings.TrimSpace(stderr.String())))
	}
	patch := out.buf.Bytes()
	if err := RefuseCopiesAndRenames(patch); err != nil {
		return nil, err
	}
	return patch, nil
}

func DiffStat(ws *copyrecord.Workspace, t0, t1, kind string) (string, error) {
	out, err := ws.Git(nil, append(append([]string{}, diffFlags...), kind, t0, t1)...)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func RefuseCopiesAndRenames(patch []byte) error {
	for _, line := range bytes.Split(patch, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("copy from ")) || bytes.HasPrefix(line, []byte("rename from ")) {
			return fmt.Errorf("bubble: internal error: the patch names a file to copy or rename (%s); nothing was written", readout.Inline(string(line)))
		}
	}
	return nil
}
