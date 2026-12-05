// Package thumbs makes and caches JPEG thumbnails and previews of images.
package thumbs

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // register decoders used by imaging.Open
	_ "image/png"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disintegration/imaging"
	_ "golang.org/x/image/webp" // WebP decoder
	"golang.org/x/sync/singleflight"
)

// Sizes are the longest-edge pixel sizes clients may ask for: grid
// thumbnails, viewer placeholders and full-screen previews.
var Sizes = []int{256, 1024, 2048}

const (
	workers       = 3
	jpegQuality   = 82
	ffmpegTimeout = 30 * time.Second
	// pruneEvery bounds how often the cache size is checked.
	pruneEvery = 50
)

var (
	ErrUnsupported = errors.New("thumbs: unsupported file type")
	ErrBadSize     = errors.New("thumbs: unsupported size")
)

type Options struct {
	CacheDir string
	MaxBytes int64
	// FFmpeg is the path to ffmpeg, used for HEIC/HEIF. Empty disables them.
	FFmpeg string
	Logger *slog.Logger
}

type Service struct {
	opts      Options
	sem       chan struct{}
	group     singleflight.Group
	generated atomic.Int64
	pruneMu   sync.Mutex
}

func New(opts Options) (*Service, error) {
	if err := os.MkdirAll(opts.CacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("thumbs: create cache dir: %w", err)
	}
	return &Service{opts: opts, sem: make(chan struct{}, workers)}, nil
}

var pureGo = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true}
var viaFFmpeg = map[string]bool{".heic": true, ".heif": true}

// Supports reports whether a thumbnail can be made for name.
func (s *Service) Supports(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return pureGo[ext] || (viaFFmpeg[ext] && s.opts.FFmpeg != "")
}

// Get returns the path of a cached JPEG of src scaled to fit size×size,
// creating it if needed. key identifies the file for the cache (share id and
// client path); the modified time and size are added so edits invalidate it.
func (s *Service) Get(ctx context.Context, key, src string, info fs.FileInfo, size int) (string, error) {
	if !slices.Contains(Sizes, size) {
		return "", ErrBadSize
	}
	if !s.Supports(src) {
		return "", ErrUnsupported
	}
	sum := sha1.Sum([]byte(key + "|" + strconv.FormatInt(info.Size(), 10) + "|" + strconv.FormatInt(info.ModTime().UnixNano(), 10)))
	out := filepath.Join(s.opts.CacheDir, hex.EncodeToString(sum[:])+"-"+strconv.Itoa(size)+".jpg")
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}

	// Concurrent requests for the same thumbnail share one generation.
	_, err, _ := s.group.Do(out, func() (any, error) {
		if _, err := os.Stat(out); err == nil {
			return nil, nil
		}
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { <-s.sem }()
		if err := s.generate(ctx, src, out, size); err != nil {
			return nil, err
		}
		if s.generated.Add(1)%pruneEvery == 0 {
			go s.Prune()
		}
		return nil, nil
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

func (s *Service) generate(ctx context.Context, src, out string, size int) error {
	tmp, err := os.CreateTemp(s.opts.CacheDir, ".gen-*.jpg")
	if err != nil {
		return fmt.Errorf("thumbs: temp file: %w", err)
	}
	tmpName := tmp.Name()
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("thumbs: temp file: %w", err)
	}
	defer os.Remove(tmpName) // no-op after a successful rename

	if viaFFmpeg[strings.ToLower(filepath.Ext(src))] {
		err = s.ffmpeg(ctx, src, tmpName, size)
	} else {
		err = resize(src, tmpName, size)
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmpName, out); err != nil {
		return fmt.Errorf("thumbs: store: %w", err)
	}
	return nil
}

// resize decodes with EXIF orientation applied, so phone photos are upright.
func resize(src, out string, size int) error {
	img, err := imaging.Open(src, imaging.AutoOrientation(true))
	if err != nil {
		return fmt.Errorf("thumbs: decode: %w", err)
	}
	b := img.Bounds()
	var scaled image.Image = img
	if b.Dx() > size || b.Dy() > size {
		scaled = imaging.Fit(img, size, size, imaging.Lanczos)
	}
	if err := imaging.Save(scaled, out, imaging.JPEGQuality(jpegQuality)); err != nil {
		return fmt.Errorf("thumbs: encode: %w", err)
	}
	return nil
}

func (s *Service) ffmpeg(ctx context.Context, src, out string, size int) error {
	ctx, cancel := context.WithTimeout(ctx, ffmpegTimeout)
	defer cancel()
	scale := fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", size, size)
	cmd := exec.CommandContext(ctx, s.opts.FFmpeg,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-i", src, "-frames:v", "1", "-vf", scale, "-q:v", "3", "-f", "image2", out)
	configureCmd(cmd)
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("thumbs: ffmpeg: %w: %s", err, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Prune deletes the oldest cached files until the cache fits MaxBytes.
func (s *Service) Prune() {
	if !s.pruneMu.TryLock() {
		return
	}
	defer s.pruneMu.Unlock()

	type file struct {
		path string
		size int64
		mod  time.Time
	}
	var all []file
	var total int64
	entries, err := os.ReadDir(s.opts.CacheDir)
	if err != nil {
		s.opts.Logger.Warn("thumbs: read cache", "error", err)
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || info.IsDir() || strings.HasPrefix(e.Name(), ".gen-") {
			continue
		}
		all = append(all, file{filepath.Join(s.opts.CacheDir, e.Name()), info.Size(), info.ModTime()})
		total += info.Size()
	}
	if total <= s.opts.MaxBytes {
		return
	}
	slices.SortFunc(all, func(a, b file) int { return a.mod.Compare(b.mod) })
	for _, f := range all {
		if total <= s.opts.MaxBytes {
			break
		}
		if err := os.Remove(f.path); err != nil {
			s.opts.Logger.Warn("thumbs: prune", "path", f.path, "error", err)
			continue
		}
		total -= f.size
	}
}
