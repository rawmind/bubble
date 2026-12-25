package copyrecord

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	writtenDir   = "written"
	writtenState = "state"
	writtenMagic = "bubble-written 1"
)

type WrittenPatch struct {
	Tree    string
	Listing []byte
}

func (r *Record) writtenHeader() string {
	return writtenMagic + " " + r.Tree + " " + r.Time + " "
}

func (r *Record) SaveWrittenPatch(ws *Workspace, tree string, listing []byte) error {
	tmp, err := os.MkdirTemp(r.Dir, workspacePrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.Rename(ws.Path("objects"), filepath.Join(tmp, "objects")); err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(tmp, writtenState), append([]byte(r.writtenHeader()+tree+"\x00"), listing...)); err != nil {
		return err
	}
	if err := r.DropWrittenPatch(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(r.Dir, writtenDir))
}

func (r *Record) WrittenPatch() (WrittenPatch, bool) {
	data, err := os.ReadFile(filepath.Join(r.Dir, writtenDir, writtenState))
	if err != nil {
		return WrittenPatch{}, false
	}
	head, listing, ok := bytes.Cut(data, []byte{0})
	tree, matches := strings.CutPrefix(string(head), r.writtenHeader())
	if !ok || !matches || !isHexID(tree) || len(tree) != idLength(r.ObjectFormat) {
		return WrittenPatch{}, false
	}
	return WrittenPatch{Tree: tree, Listing: listing}, true
}

func (r *Record) DropWrittenPatch() error {
	old, err := os.MkdirTemp(r.Dir, workspacePrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(old)
	err = os.Rename(filepath.Join(r.Dir, writtenDir), filepath.Join(old, writtenDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (w *Workspace) LoadWrittenPatch() error {
	src := filepath.Join(w.rec.Dir, writtenDir, "objects")
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(w.Path("objects"), rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return os.Link(p, target)
	})
}
