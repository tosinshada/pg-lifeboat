package cli

import (
	"io"
	"log/slog"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

// NewLogger returns a logger writing to w (standard error in practice) at the
// given level, as key/value text or, for config.LogFormatJSON, one JSON object
// per line. Both formats carry time, level and msg on every line.
func NewLogger(w io.Writer, level slog.Level, format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	if format == config.LogFormatJSON {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}
