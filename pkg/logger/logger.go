// Package logger provides a thin, opinionated wrapper around zerolog. It emits
// structured JSON in production and human-readable output in development, and
// exposes helpers for attaching contextual fields such as request_id.
package logger

import (
	"io"
	"os"
	"time"

	"github.com/rs/zerolog"
)

const (
	envProduction = "production"

	FieldRequestID = "request_id"
)

// Logger is a zerolog-backed structured logger.
type Logger struct {
	zl zerolog.Logger
}

// New constructs a Logger appropriate for the given application environment.
// In production the output is JSON on stdout; otherwise a pretty console writer
// is used to aid local development.
func New(appEnv string) *Logger {
	zerolog.TimeFieldFormat = time.RFC3339Nano

	var w io.Writer = os.Stdout
	if appEnv != envProduction {
		w = zerolog.ConsoleWriter{Out: os.Stdout, TimeFormat: time.RFC3339}
	}

	zl := zerolog.New(w).With().Timestamp().Logger()
	return &Logger{zl: zl}
}

// Info logs an informational message.
func (l *Logger) Info(msg string) {
	l.zl.Info().Msg(msg)
}

// Error logs an error message, attaching the wrapped error if non-nil.
func (l *Logger) Error(err error, msg string) {
	event := l.zl.Error()
	if err != nil {
		event = event.Err(err)
	}
	event.Msg(msg)
}

// Fatal logs the message at fatal level and terminates the process with status 1.
func (l *Logger) Fatal(err error, msg string) {
	event := l.zl.Fatal()
	if err != nil {
		event = event.Err(err)
	}
	event.Msg(msg)
}

// With returns a child Logger with the given field appended to its context.
func (l *Logger) With(key string, value any) *Logger {
	return &Logger{zl: l.zl.With().Interface(key, value).Logger()}
}

// WithRequestID returns a child Logger annotated with a request_id field.
func (l *Logger) WithRequestID(id string) *Logger {
	return &Logger{zl: l.zl.With().Str(FieldRequestID, id).Logger()}
}

// Zerolog returns the underlying zerolog.Logger for callers that need the
// richer structured-logging API (typed field accumulators, nested objects,
// etc.). The wrapper is intentionally narrow — this escape hatch is for
// internal/* packages that take zerolog.Logger directly (e.g. marzban_client,
// and the Step 4 service constructors).
func (l *Logger) Zerolog() zerolog.Logger {
	return l.zl
}
