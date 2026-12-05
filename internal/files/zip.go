package files

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// MaxZipItems caps how many paths one zip may select.
const MaxZipItems = 1000

// Located is a resolved file for routes that need the disk path.
type Located struct {
	ShareID string
	Path    string // client path
	Abs     string
	Info    fs.FileInfo
}

// LocateFile resolves a client path to an existing regular file.
func (s *Service) LocateFile(clientPath string) (Located, error) {
	t, err := s.resolve(clientPath)
	if err != nil {
		return Located{}, err
	}
	info, err := os.Stat(t.abs)
	if err != nil {
		return Located{}, notExist(err)
	}
	if !info.Mode().IsRegular() {
		return Located{}, ErrNotFile
	}
	return Located{ShareID: t.share.ID, Path: t.client, Abs: t.abs, Info: info}, nil
}

// CheckZip validates a selection before a zip link is issued.
func (s *Service) CheckZip(paths []string) error {
	if len(paths) == 0 || len(paths) > MaxZipItems {
		return fmt.Errorf("%w: select 1-%d items", ErrBadQuery, MaxZipItems)
	}
	for _, p := range paths {
		t, err := s.resolve(p)
		if err != nil {
			return err
		}
		if _, err := os.Stat(t.abs); err != nil {
			return notExist(err)
		}
	}
	return nil
}

// WriteZip streams the selected files and folders into w without a temp
// file. Entries are stored, not compressed: photos and videos are already
// compressed, and storing keeps the laptop's CPU free. Hidden, internal and
// linked entries are skipped, as in listings.
func (s *Service) WriteZip(ctx context.Context, paths []string, w io.Writer) error {
	zw := zip.NewWriter(w)
	used := map[string]bool{}
	for _, p := range paths {
		t, err := s.resolve(p)
		if err != nil {
			return err
		}
		name := path.Base(t.client)
		if t.rel == "" {
			name = t.share.Name
		}
		name = uniqueZipName(sanitizeZipName(name), used)
		if err := s.addToZip(ctx, zw, t.abs, name); err != nil {
			return err
		}
	}
	return zw.Close()
}

func (s *Service) addToZip(ctx context.Context, zw *zip.Writer, root, name string) error {
	info, err := os.Stat(root)
	if err != nil {
		return notExist(err)
	}
	if !info.IsDir() {
		return zipFile(ctx, zw, root, name, info)
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			s.logger.Warn("files: zip skip unreadable", "path", p, "error", err)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		if p != root && hiddenNames[strings.ToLower(d.Name())] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil || (p != root && isHiddenOrSystem(fi)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		entry := path.Join(name, filepath.ToSlash(rel))
		switch {
		case fi.IsDir():
			_, err := zw.CreateHeader(&zip.FileHeader{Name: entry + "/", Modified: fi.ModTime()})
			return err
		case fi.Mode().IsRegular():
			return zipFile(ctx, zw, p, entry, fi)
		default:
			// Symlinks, junctions and devices are not followed.
			return nil
		}
	})
}

func zipFile(ctx context.Context, zw *zip.Writer, src, name string, info fs.FileInfo) error {
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	hdr.Name = name
	hdr.Method = zip.Store
	dst, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(dst, ctxReader{ctx, f})
	return err
}

// ctxReader stops a long copy when the client disconnects.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func sanitizeZipName(n string) string {
	n = strings.NewReplacer("/", "_", "\\", "_").Replace(n)
	if n == "" || n == "." || n == ".." {
		return "item"
	}
	return n
}

func uniqueZipName(name string, used map[string]bool) string {
	candidate := name
	for i := 1; used[strings.ToLower(candidate)]; i++ {
		ext := path.Ext(name)
		candidate = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext)
	}
	used[strings.ToLower(candidate)] = true
	return candidate
}
