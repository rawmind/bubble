package vm

import (
	"archive/tar"
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"bubble/internal/config"
	"bubble/internal/copyrecord"
	"bubble/internal/hostexport"
	"bubble/internal/readout"
)

var (
	maxPullFileBytes  int64 = 256 << 20
	maxPullTotalBytes int64 = 1 << 30
)

const maxLinkTarget = 4096

var errTreeMoved = &listingError{msg: "the sandbox copy changed while bubble read it"}

type treeMovedError struct{ name string }

func (e *treeMovedError) Error() string { return errTreeMoved.Error() }

func (e *treeMovedError) Unwrap() error { return errTreeMoved }

func treeMoved(name, reason string, args ...any) error {
	slog.Debug("the sandbox copy moved while bubble read it", append([]any{"reason", reason, "name", name}, args...)...)
	return &treeMovedError{name: name}
}

func refuseUnreadable(entries ...[]hostexport.Entry) error {
	var names []string
	for _, list := range entries {
		for _, e := range list {
			if e.Kind == hostexport.KindUnreadable {
				names = append(names, e.Name)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	return listingFail("the sandbox user cannot read these files, so bubble cannot export them, and nothing was written: %s. In the sandbox, make them readable (`chmod u+r <file>`), then export again; new files you do not need can also be deleted or added to .gitignore. If root owns files of this project, starting `bubble shell` gives them back to the sandbox user; it does not do that for repos added to the project", quoteNames(names))
}

const secondLookScript = `xargs -0 -r sh -c 'for p; do r=${p#./}; d=.; bad=; while :; do case $r in */*) d=$d/${r%%/*}; r=${r#*/}; if [ -L "$d" ] || [ ! -d "$d" ]; then bad=1; break; fi ;; *) break ;; esac; done; if [ -n "$bad" ]; then printf x; elif [ -L "$p" ]; then printf l; elif [ -f "$p" ]; then printf f; elif [ -d "$p" ]; then printf d; elif [ -e "$p" ]; then printf o; else printf x; fi; done' sh; printf ' end %d' "$?"`

const pullScript = `tar --null --verbatim-files-from --no-recursion --hard-dereference -T - -cf -; printf 'bubble-tar-end %d\n' "$?"`

func toHostEntry(e listEntry) hostexport.Entry {
	return hostexport.Entry{
		Kind:  e.kind,
		Mode:  e.mode,
		Size:  e.size,
		Mtime: hostexport.Stamp{Sec: e.mtime.sec, Nsec: e.mtime.nsec},
		Ctime: hostexport.Stamp{Sec: e.ctime.sec, Nsec: e.ctime.nsec},
		Name:  e.name,
	}
}

func formatFindTime(t fileTime) string {
	if t.sec < 0 && t.nsec > 0 {
		return fmt.Sprintf("-%d.%09d", -(t.sec + 1), 1_000_000_000-int64(t.nsec))
	}
	return fmt.Sprintf("%d.%09d", t.sec, t.nsec)
}

func encodeListing(entries []listEntry) []byte {
	var b bytes.Buffer
	for _, e := range entries {
		fmt.Fprintf(&b, "%c %o %d %s %s %s\x00", e.kind, e.mode, e.size, formatFindTime(e.mtime), formatFindTime(e.ctime), e.name)
	}
	b.WriteString("end 0\x00")
	return b.Bytes()
}

func decodeListing(data []byte) ([]listEntry, error) {
	return parseListing(bytes.NewReader(data), maxListEntries, maxListNameBytes)
}

var saveCopyListing = func(lock workspaceLock, vmName string, cfg config.Config, dest, recordDir string) {
	rec, err := copyrecord.Open(recordDir)
	if err != nil {
		slog.Debug("no copy record to save a listing into", "dir", recordDir, "err", err)
		return
	}
	j, err := newJailSpec(vmName, cfg, dest)
	if err != nil {
		warnNoListing(err)
		return
	}
	entries, err := listCopy(lock, j)
	if err != nil {
		warnNoListing(err)
		return
	}
	if err := rec.SaveListing(encodeListing(entries)); err != nil {
		warnNoListing(err)
	}
}

func warnNoListing(err error) {
	fmt.Fprintf(workspaceNoticeWriter, "bubble: warning: could not save the list of copied files (%s); each export will read every copied file from the sandbox, which is slower\n", readout.Inline(err.Error()))
}

func jailPathList(names []string) []byte {
	var b bytes.Buffer
	for _, n := range names {
		b.WriteString("./")
		b.WriteString(n)
		b.WriteByte(0)
	}
	return b.Bytes()
}

func secondLook(lock workspaceLock, j jailSpec, names []string) (string, error) {
	if len(names) == 0 {
		return "", nil
	}
	var answer []byte
	err := runJail(lock, j, jailPathList(names), secondLookScript, func(r io.Reader) error {
		data, err := io.ReadAll(io.LimitReader(r, int64(len(names))+64))
		if err != nil {
			return listingFail("reading the second look at missing files failed: %v", err)
		}
		answer = data
		return nil
	})
	if err != nil {
		return "", err
	}
	letters, trailer, ok := strings.Cut(string(answer), " end ")
	if !ok || trailer != "0" || len(letters) != len(names) || strings.Trim(letters, "fldox") != "" {
		return "", listingFail("the second look at missing files in the sandbox gave an answer bubble cannot read")
	}
	return letters, nil
}

type pulledFile struct {
	mode   string
	mark   int
	target string
}

type pullBudget struct {
	total       int64
	known       map[string]int64
	format      string
	copiedLinks map[string]string
}

func (b *pullBudget) spend(size int64) error {
	b.total += size
	if b.total > maxPullTotalBytes {
		return listingFail("the changed files in the sandbox add up to more than %d MiB, the most one export takes; nothing was written", maxPullTotalBytes>>20)
	}
	return nil
}

func (b *pullBudget) isCopiedLink(name, target string) bool {
	id, ok := b.copiedLinks[name]
	return ok && id == hostexport.BlobID(b.format, []byte(target))
}

func fromHostEntry(e hostexport.Entry) listEntry {
	return listEntry{
		kind:  e.Kind,
		mode:  e.Mode,
		size:  e.Size,
		mtime: fileTime{sec: e.Mtime.Sec, nsec: e.Mtime.Nsec},
		ctime: fileTime{sec: e.Ctime.Sec, nsec: e.Ctime.Nsec},
		name:  e.Name,
	}
}

func pullFiles(lock workspaceLock, j jailSpec, names []string, im *hostexport.Importer, budget *pullBudget) (map[string]pulledFile, error) {
	pulled := make(map[string]pulledFile, len(names))
	if len(names) == 0 {
		return pulled, nil
	}
	err := runJail(lock, j, jailPathList(names), pullScript, func(r io.Reader) error {
		br := bufio.NewReaderSize(r, 1<<16)
		tr := tar.NewReader(br)
		for _, want := range names {
			hdr, err := tr.Next()
			if err != nil {
				return treeMoved(want, "tar ended early", "err", err)
			}
			if strings.TrimPrefix(hdr.Name, "./") != want {
				return treeMoved(want, "tar member out of order", "got", hdr.Name)
			}
			switch hdr.Typeflag {
			case tar.TypeReg:
				if hdr.Size < 0 {
					return listingFail("the sandbox file %s has a bad size", strconv.Quote(want))
				}
				if copied, ok := budget.known[want]; !ok || copied != hdr.Size {
					if hdr.Size > maxPullFileBytes {
						return listingFail("the sandbox file %s is larger than %d MiB, the most an export takes; nothing was written", strconv.Quote(want), maxPullFileBytes>>20)
					}
					if err := budget.spend(hdr.Size); err != nil {
						return err
					}
				}
				mark, err := im.Add(tr, hdr.Size)
				if err != nil {
					return listingFail("storing %s failed: %v", strconv.Quote(want), err)
				}
				mode := hostexport.ModeFile
				if hdr.Mode&0o100 != 0 {
					mode = hostexport.ModeExec
				}
				pulled[want] = pulledFile{mode: mode, mark: mark}
			case tar.TypeSymlink:
				if isGitSpecialLinkName(lastPart(want)) && !budget.isCopiedLink(want, hdr.Linkname) {
					return listingFail("the sandbox has a symlink named like a git control file (.gitmodules, .gitattributes, .gitignore, .mailmap), which bubble does not export as a link: %s", strconv.Quote(want))
				}
				if hdr.Linkname == "" || len(hdr.Linkname) > maxLinkTarget || strings.IndexByte(hdr.Linkname, 0) >= 0 {
					return listingFail("the sandbox symlink %s has a target bubble does not export", strconv.Quote(want))
				}
				if err := budget.spend(int64(len(hdr.Linkname))); err != nil {
					return err
				}
				mark, err := im.Add(strings.NewReader(hdr.Linkname), int64(len(hdr.Linkname)))
				if err != nil {
					return listingFail("storing %s failed: %v", strconv.Quote(want), err)
				}
				pulled[want] = pulledFile{mode: hostexport.ModeLink, mark: mark, target: hdr.Linkname}
			default:
				return treeMoved(want, "tar member of another type", "type", hdr.Typeflag)
			}
		}
		if hdr, err := tr.Next(); !errors.Is(err, io.EOF) {
			return treeMoved("", "tar has more members than asked for", "err", err, "hdr", hdr)
		}
		rest, err := io.ReadAll(io.LimitReader(br, 1<<16))
		if err != nil {
			return treeMoved("", "tar trailer unreadable", "err", err)
		}
		trailer := strings.TrimRight(strings.TrimLeft(string(rest), "\x00"), "\n")
		switch trailer {
		case "bubble-tar-end 0":
			return nil
		case "bubble-tar-end 1":
			return treeMoved("", "tar exit status", "trailer", trailer)
		default:
			return listingFail("reading files from the sandbox failed (tar did not finish cleanly)")
		}
	})
	if err != nil {
		return nil, err
	}
	return pulled, nil
}
