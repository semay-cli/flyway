package flyway

import (
	"log/slog"
	"os"
)

// Logger receives operational detail from Migrate, Validate, and Repair.
// *slog.Logger implements Logger. The default logger writes Info and above to stderr
// so a host process still sees why a migration failed when it drops the returned error.
type Logger interface {
	Debug(msg string, args ...any)
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

func newDefaultLogger() Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
}
