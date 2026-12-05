// Package logging sets up the agent's rotating JSON log file.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"gopkg.in/natefinch/lumberjack.v2"
)

// Setup writes logs to dir/agent.log, rotating at 10 MB and keeping 5 files.
// The release build has no console, so toStderr is only useful in development.
func Setup(dir string, toStderr bool) (*slog.Logger, io.Closer, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("logging: create dir: %w", err)
	}
	file := &lumberjack.Logger{
		Filename:   filepath.Join(dir, "agent.log"),
		MaxSize:    10,
		MaxBackups: 5,
	}
	var w io.Writer = file
	if toStderr {
		w = io.MultiWriter(file, os.Stderr)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo})), file, nil
}
