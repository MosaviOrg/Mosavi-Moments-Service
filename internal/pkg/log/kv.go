package log

import (
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// KVLogger writes leveled lines made of a constant message and alternating key/value pairs (the log/slog style):
//
//	log.KV().Warn("svcstream: read failed, retrying", "service", svc, "err", err)
//
// It has the method set of the Go-Common logsink.Logger, so it is the value to pass to the Go-Common packages that take
// a leveled logger, for example svcstream.Consumer{Logger: log.KV()}. The configured level and format apply, lines
// carry the trace ids bound to the calling goroutine, error values are reduced by logmask.Error like the arguments of
// the package functions, and ERROR lines carry a stack trace.
type KVLogger struct{}

// KV returns a KVLogger on the global logger (looked up at each call, so it follows Setup).
func KV() KVLogger { return KVLogger{} }

func (KVLogger) Debug(msg string, keysAndValues ...any) {
	kvWrite(zapcore.DebugLevel, msg, keysAndValues)
}
func (KVLogger) Info(msg string, keysAndValues ...any) {
	kvWrite(zapcore.InfoLevel, msg, keysAndValues)
}
func (KVLogger) Warn(msg string, keysAndValues ...any) {
	kvWrite(zapcore.WarnLevel, msg, keysAndValues)
}
func (KVLogger) Error(msg string, keysAndValues ...any) {
	kvWrite(zapcore.ErrorLevel, msg, keysAndValues)
}

// kvWrite writes one KVLogger line. A line that already carries the stack of a recovered panic (key "stack", as
// Go-Common writes it) does not get a second stack trace from the logger.
func kvWrite(level zapcore.Level, msg string, keysAndValues []any) {
	l := currentLogger()
	if !l.Core().Enabled(level) {
		return
	}
	// the global logger skips one frame; kvWrite is a second one, so the caller is the line that called the KVLogger
	l = withTraceScope(l, currentTraceScope()).WithOptions(zap.AddCallerSkip(1))
	if level == zapcore.ErrorLevel && hasKey(keysAndValues, "stack") {
		l = l.WithOptions(zap.AddStacktrace(zapcore.FatalLevel))
	}
	s := l.Sugar()
	kv := safeArgs(keysAndValues)
	switch level {
	case zapcore.DebugLevel:
		s.Debugw(msg, kv...)
	case zapcore.InfoLevel:
		s.Infow(msg, kv...)
	case zapcore.WarnLevel:
		s.Warnw(msg, kv...)
	default:
		s.Errorw(msg, kv...)
	}
}

// hasKey reports whether the alternating key/value list has the key.
func hasKey(keysAndValues []any, key string) bool {
	for i := 0; i < len(keysAndValues); i += 2 {
		if k, ok := keysAndValues[i].(string); ok && k == key {
			return true
		}
	}
	return false
}
