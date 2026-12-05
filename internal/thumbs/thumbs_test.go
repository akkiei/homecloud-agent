package thumbs

import (
	"context"
	"errors"
	"image"
	"image/color"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/disintegration/imaging"
)

func newService(t *testing.T, maxBytes int64, ffmpeg string) *Service {
	t.Helper()
	s, err := New(Options{CacheDir: filepath.Join(t.TempDir(), "thumbs"), MaxBytes: maxBytes, FFmpeg: ffmpeg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func writeImage(t *testing.T, name string, w, h int) (string, os.FileInfo) {
	t.Helper()
	img := imaging.New(w, h, color.NRGBA{R: 200, G: 100, B: 50, A: 255})
	p := filepath.Join(t.TempDir(), name)
	if err := imaging.Save(img, p); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, info
}

func dims(t *testing.T, p string) image.Point {
	t.Helper()
	img, err := imaging.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	return img.Bounds().Size()
}

func TestThumbnailFitsAndIsCached(t *testing.T) {
	s := newService(t, 1<<30, "")
	src, info := writeImage(t, "photo.png", 4000, 3000)

	out, err := s.Get(context.Background(), "photos|/photos/photo.png", src, info, 256)
	if err != nil {
		t.Fatal(err)
	}
	if got := dims(t, out); got != image.Pt(256, 192) {
		t.Fatalf("thumbnail size = %v", got)
	}
	stat1, _ := os.Stat(out)
	again, err := s.Get(context.Background(), "photos|/photos/photo.png", src, info, 256)
	if err != nil || again != out {
		t.Fatalf("second Get = %q, %v", again, err)
	}
	stat2, _ := os.Stat(out)
	if !stat1.ModTime().Equal(stat2.ModTime()) {
		t.Fatal("cached thumbnail was regenerated")
	}
}

func TestSmallImagesAreNotUpscaled(t *testing.T) {
	s := newService(t, 1<<30, "")
	src, info := writeImage(t, "small.jpg", 100, 80)
	out, err := s.Get(context.Background(), "k", src, info, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if got := dims(t, out); got != image.Pt(100, 80) {
		t.Fatalf("size = %v", got)
	}
}

func TestChangedFileGetsNewThumbnail(t *testing.T) {
	s := newService(t, 1<<30, "")
	src, info := writeImage(t, "a.png", 500, 500)
	first, _ := s.Get(context.Background(), "k", src, info, 256)
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(src, later, later); err != nil {
		t.Fatal(err)
	}
	info2, _ := os.Stat(src)
	second, err := s.Get(context.Background(), "k", src, info2, 256)
	if err != nil || second == first {
		t.Fatalf("thumbnail not refreshed after edit: %q %q %v", first, second, err)
	}
}

func TestRefusals(t *testing.T) {
	s := newService(t, 1<<30, "")
	src, info := writeImage(t, "a.png", 10, 10)
	if _, err := s.Get(context.Background(), "k", src, info, 300); !errors.Is(err, ErrBadSize) {
		t.Fatalf("bad size err = %v", err)
	}
	if _, err := s.Get(context.Background(), "k", "/x/doc.pdf", info, 256); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("pdf err = %v", err)
	}
	if s.Supports("photo.HEIC") {
		t.Fatal("HEIC supported without ffmpeg")
	}
}

func TestConcurrentRequestsShareOneGeneration(t *testing.T) {
	s := newService(t, 1<<30, "")
	src, info := writeImage(t, "a.png", 2000, 2000)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Get(context.Background(), "k", src, info, 1024); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := s.generated.Load(); n != 1 {
		t.Fatalf("generated %d times, want 1", n)
	}
}

func TestPruneRemovesOldestFirst(t *testing.T) {
	s := newService(t, 0, "")
	var outs []string
	for i, name := range []string{"a.png", "b.png", "c.png"} {
		src, info := writeImage(t, name, 300, 300)
		out, err := s.Get(context.Background(), name, src, info, 256)
		if err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(time.Duration(i-3) * time.Hour)
		if err := os.Chtimes(out, old, old); err != nil {
			t.Fatal(err)
		}
		outs = append(outs, out)
	}
	st, _ := os.Stat(outs[2])
	s.opts.MaxBytes = st.Size()
	s.Prune()
	for i, o := range outs {
		_, err := os.Stat(o)
		if exists := err == nil; exists != (i == 2) {
			t.Errorf("file %d exists = %v", i, exists)
		}
	}
}

func TestHEICViaFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	s := newService(t, 1<<30, ffmpeg)
	// ffmpeg reads by content, so a PNG named .heic exercises the same path.
	src, info := writeImage(t, "photo.png", 3000, 2000)
	heic := filepath.Join(filepath.Dir(src), "photo.heic")
	if err := os.Rename(src, heic); err != nil {
		t.Fatal(err)
	}
	out, err := s.Get(context.Background(), "k", heic, info, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if got := dims(t, out); got.X != 1024 {
		t.Fatalf("size = %v", got)
	}
}
