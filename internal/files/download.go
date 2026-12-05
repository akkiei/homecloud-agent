package files

import (
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"strings"
)

// Open opens a file for download. The caller must close it.
func (s *Service) Open(clientPath string) (*os.File, fs.FileInfo, error) {
	t, err := s.resolve(clientPath)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(t.abs)
	if err != nil {
		return nil, nil, notExist(err)
	}
	info, err := f.Stat()
	if err != nil {
		return nil, nil, closeWith(f, fmt.Errorf("files: stat: %w", err))
	}
	if info.IsDir() {
		return nil, nil, closeWith(f, ErrNotFile)
	}
	return f, info, nil
}

func closeWith(f *os.File, err error) error {
	if cerr := f.Close(); cerr != nil {
		return fmt.Errorf("%w (close: %v)", err, cerr)
	}
	return err
}

// knownTypes takes precedence over the OS table, which on Windows comes from
// the registry and differs between machines.
var knownTypes = map[string]string{
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".heic": "image/heic",
	".heif": "image/heif",
	".svg":  "image/svg+xml",
	".pdf":  "application/pdf",
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mov":  "video/quicktime",
	".webm": "video/webm",
	".mkv":  "video/x-matroska",
	".mp3":  "audio/mpeg",
	".m4a":  "audio/mp4",
	".wav":  "audio/wav",
	".ogg":  "audio/ogg",
	".flac": "audio/flac",
	".txt":  "text/plain; charset=utf-8",
	".md":   "text/markdown; charset=utf-8",
	".csv":  "text/csv; charset=utf-8",
	".json": "application/json",
	".html": "text/html; charset=utf-8",
	".htm":  "text/html; charset=utf-8",
	".zip":  "application/zip",
}

func MimeType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if t, ok := knownTypes[ext]; ok {
		return t
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

// inlineSafe lists types a browser may render from the agent's origin.
// HTML, SVG, XML and unknown types can run script and are always downloaded.
var inlineSafe = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true,
	"image/avif": true, "image/bmp": true,
	"application/pdf": true,
	"video/mp4":       true, "video/quicktime": true, "video/webm": true,
	"audio/mpeg": true, "audio/mp4": true, "audio/wav": true, "audio/ogg": true, "audio/flac": true,
	"text/plain": true,
}

func InlineSafe(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && inlineSafe[mediaType]
}
