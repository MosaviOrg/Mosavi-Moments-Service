package log

import (
	"context"
	"log/slog"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"go.uber.org/fx/fxevent"
)

// FxLogger returns the logger for fx's own events (fx.WithLogger): every event at DEBUG and failures at ERROR, written
// through the service logger (configured level and format, error texts sanitised by logmask). Without it fx prints
// plain-text "[Fx]" lines to stderr at every start, whatever the configured level.
func FxLogger() fxevent.Logger {
	l := &fxevent.SlogLogger{Logger: slog.New(fxHandler{})}
	l.UseLogLevel(slog.LevelDebug)
	l.UseErrorLevel(slog.LevelError)
	return l
}

// fxHandler forwards slog records to the service logger at their level, attributes as fields.
type fxHandler struct{ attrs []slog.Attr }

func (fxHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h fxHandler) Handle(_ context.Context, r slog.Record) error {
	kv := make([]any, 0, 2*(len(h.attrs)+r.NumAttrs()))
	add := func(a slog.Attr) bool {
		kv = append(kv, a.Key, fxValue(a))
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	msg := "fx: " + r.Message
	switch {
	case r.Level >= slog.LevelError:
		KV().Error(msg, kv...)
	case r.Level >= slog.LevelWarn:
		KV().Warn(msg, kv...)
	case r.Level >= slog.LevelInfo:
		KV().Info(msg, kv...)
	default:
		KV().Debug(msg, kv...)
	}
	return nil
}

// fxValue returns the field value of an fx attribute: fx writes errors as the string attribute "error" (scrubbed like
// every logged error text) and lists (output types, parameters) as groups (written as a list of strings).
func fxValue(a slog.Attr) any {
	v := a.Value.Resolve()
	switch {
	case v.Kind() == slog.KindGroup:
		list := make([]string, 0, len(v.Group()))
		for _, item := range v.Group() {
			list = append(list, item.Value.String())
		}
		return list
	case a.Key == "error" && v.Kind() == slog.KindString:
		return logmask.Sanitize(v.String())
	}
	if err, ok := v.Any().(error); ok {
		return logmask.Error(err)
	}
	return v.Any()
}

func (h fxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return fxHandler{attrs: append(append([]slog.Attr(nil), h.attrs...), attrs...)}
}

// WithGroup is not used by fx; attributes stay flat.
func (h fxHandler) WithGroup(string) slog.Handler { return h }
