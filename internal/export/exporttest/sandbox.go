package exporttest

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func Answer(root, script string, stdin []byte, tarExit int) ([]byte, error) {
	var out bytes.Buffer
	switch {
	case strings.HasPrefix(script, "find . "):
		list(root, &out)
	case strings.HasPrefix(script, "xargs -0 -r sh -c 'for p;"):
		secondLook(root, stdin, &out)
	case strings.HasPrefix(script, "xargs -0 -r sh -c 'find "):
		parents(root, stdin, &out)
	case strings.HasPrefix(script, "tar "):
		pull(root, stdin, tarExit, &out)
	default:
		return nil, fmt.Errorf("unexpected sandbox script %q", script)
	}
	return out.Bytes(), nil
}

func kindOf(m fs.FileMode) byte {
	switch {
	case m.IsRegular():
		return 'f'
	case m.IsDir():
		return 'd'
	case m&fs.ModeSymlink != 0:
		return 'l'
	case m&fs.ModeNamedPipe != 0:
		return 'p'
	case m&fs.ModeSocket != 0:
		return 's'
	case m&fs.ModeCharDevice != 0:
		return 'c'
	default:
		return 'b'
	}
}

func list(root string, out *bytes.Buffer) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.Name() == ".git" {
			fmt.Fprintf(out, "g 0 0 0 0 %s\x00", rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		kind := kindOf(info.Mode())
		if kind == 'f' && syscall.Access(p, 4) != nil {
			kind = 'u'
		}
		if kind == 'd' && syscall.Access(p, 5) != nil {
			record(out, 'n', info, rel)
			return filepath.SkipDir
		}
		record(out, kind, info, rel)
		return nil
	})
	out.WriteString("end 0\x00")
}

func record(out *bytes.Buffer, kind byte, info fs.FileInfo, name string) {
	m, c := statTimes(info)
	fmt.Fprintf(out, "%c %o %d %s %s %s\x00", kind, uint32(info.Mode().Perm()), info.Size(), m, c, name)
}

func parents(root string, stdin []byte, out *bytes.Buffer) {
	end := 0
	for _, name := range strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00") {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			end = 123
			continue
		}
		record(out, kindOf(info.Mode()), info, name)
	}
	fmt.Fprintf(out, "end %d\x00", end)
}

func caseSensitiveLstat(root, name string) (fs.FileInfo, error) {
	dir := root
	for _, part := range strings.Split(name, "/") {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		found := false
		for _, e := range entries {
			if e.Name() == part {
				found = true
				break
			}
		}
		if !found {
			return nil, fs.ErrNotExist
		}
		next := filepath.Join(dir, part)
		if next != filepath.Join(root, name) {
			if info, err := os.Lstat(next); err != nil || !info.IsDir() {
				return nil, fs.ErrNotExist
			}
		}
		dir = next
	}
	return os.Lstat(dir)
}

func secondLook(root string, stdin []byte, out *bytes.Buffer) {
	for _, name := range strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00") {
		info, err := caseSensitiveLstat(root, strings.TrimPrefix(name, "./"))
		switch {
		case err != nil:
			out.WriteByte('x')
		case info.Mode()&fs.ModeSymlink != 0:
			out.WriteByte('l')
		case info.Mode().IsRegular():
			out.WriteByte('f')
		case info.IsDir():
			out.WriteByte('d')
		default:
			out.WriteByte('o')
		}
	}
	out.WriteString(" end 0")
}

func pull(root string, stdin []byte, exit int, out *bytes.Buffer) {
	tw := tar.NewWriter(out)
	for _, name := range strings.Split(strings.TrimSuffix(string(stdin), "\x00"), "\x00") {
		p := filepath.Join(root, strings.TrimPrefix(name, "./"))
		info, err := caseSensitiveLstat(root, strings.TrimPrefix(name, "./"))
		if err != nil {
			exit = 2
			continue
		}
		hdr := &tar.Header{Name: name, Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				exit = 2
				continue
			}
			hdr.Typeflag, hdr.Size = tar.TypeReg, int64(len(data))
			_ = tw.WriteHeader(hdr)
			_, _ = tw.Write(data)
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, target
			_ = tw.WriteHeader(hdr)
		case info.IsDir():
			hdr.Typeflag = tar.TypeDir
			_ = tw.WriteHeader(hdr)
		}
	}
	_ = tw.Close()
	out.Write(make([]byte, 1024))
	fmt.Fprintf(out, "bubble-tar-end %d\n", exit)
}
