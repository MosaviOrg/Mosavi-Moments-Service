package log

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	OtelTraceIDKey     = "trace.id"
	OtelRootTraceIDKey = "span.id"
	ModuleKey          = "module"
	FunctionKey        = "func"
	EventKey           = "event"
	StatusKey          = "status"

	fallbackTraceID  = "system"
	duplicateWindow  = 3 * time.Second
	duplicateTTL     = 2 * time.Minute
	maxDuplicateKeys = 4096
	cleanupInterval  = 30 * time.Second
)

var (
	logger *zap.Logger
	mu     sync.RWMutex

	traceScopes sync.Map // map[uint64]traceScope

	duplicateMu          sync.Mutex
	duplicateByMessage   = make(map[string]duplicateState)
	lastDuplicateCleanup time.Time
)

func init() {
	InitLogger()
}

// InitLogger initializes the global logger.
// It accepts an optional level or env string such as:
// debug/info/warn/error/fatal or debug/release/test.
// debug / test (and the level "debug") write the console format, everything else JSON. The service itself calls
// Setup once the configuration is read; InitLogger is the start-up default and the entry point of tests.
func InitLogger(logLevelOrEnv ...string) {
	level := zapcore.InfoLevel
	console := false
	if len(logLevelOrEnv) > 0 && strings.TrimSpace(logLevelOrEnv[0]) != "" {
		level = parseLogLevel(logLevelOrEnv[0])
		console = isConsoleEnv(logLevelOrEnv[0])
	}
	install(build(level, console))
}

// Setup configures the global logger from the configuration, after it has been read.
// env is Basic.Env (release | debug | test): release writes one JSON object per line, debug and test the
// human-readable console format. level is Basic.LogLevel / LOG_LEVEL (debug | info | warn | error); empty = the level
// of env (release: info, debug / test: debug). An unknown level falls back to the level of env and is reported in err.
// Stack traces are attached to ERROR lines only (and to recovered panics, see RecoveredPanic).
func Setup(env, level string) (effective zapcore.Level, err error) {
	effective = parseLogLevel(env)
	if lv := strings.TrimSpace(level); lv != "" {
		parsed, ok := parseExplicitLevel(lv)
		if ok {
			effective = parsed
		} else {
			err = fmt.Errorf("unknown log level %q (want debug, info, warn or error), using %s", lv, effective)
		}
	}
	install(build(effective, isConsoleEnv(env)))
	return effective, err
}

// isConsoleEnv reports whether env selects the human-readable console format.
func isConsoleEnv(env string) bool {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "debug", "dev", "development", "test":
		return true
	}
	return false
}

// parseExplicitLevel parses a log level name; ok=false for anything else.
func parseExplicitLevel(level string) (zapcore.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return zapcore.DebugLevel, true
	case "info":
		return zapcore.InfoLevel, true
	case "warn", "warning":
		return zapcore.WarnLevel, true
	case "error":
		return zapcore.ErrorLevel, true
	}
	return zapcore.InfoLevel, false
}

func build(level zapcore.Level, console bool) *zap.Logger {
	newLogger, err := newConfig(level, console).Build(
		zap.AddCaller(),
		zap.AddCallerSkip(1),
		zap.AddStacktrace(stackLevels),
	)
	if err != nil {
		panic(err)
	}
	return newLogger
}

// stackLevels attaches a stack trace to ERROR lines only: FATAL is used for start-up failures, whose message says
// everything, and recovered panics carry their own stack (RecoveredPanic).
var stackLevels = zap.LevelEnablerFunc(func(l zapcore.Level) bool { return l == zapcore.ErrorLevel })

// newConfig returns the zap configuration: JSON (or console) on stderr, no sampling, stack traces on ERROR.
func newConfig(level zapcore.Level, console bool) zap.Config {
	config := zap.NewProductionConfig()
	config.EncoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder
	config.EncoderConfig.EncodeCaller = zapcore.ShortCallerEncoder
	if console {
		config.Encoding = "console"
		config.EncoderConfig.TimeKey = "T"
		config.EncoderConfig.LevelKey = "L"
		config.EncoderConfig.CallerKey = "C"
		config.EncoderConfig.MessageKey = "M"
		config.EncoderConfig.EncodeLevel = zapcore.CapitalLevelEncoder
	} else {
		config.Encoding = "json"
		config.EncoderConfig.TimeKey = "time"
		config.EncoderConfig.MessageKey = "msg"
	}
	// The package functions add the calling function as the "func" field.
	config.EncoderConfig.FunctionKey = zapcore.OmitKey
	config.Sampling = nil
	config.Level = zap.NewAtomicLevelAt(level)
	return config
}

func install(newLogger *zap.Logger) {
	mu.Lock()
	old := logger
	logger = newLogger
	mu.Unlock()

	if old != nil {
		_ = old.Sync()
	}
}

type traceScope struct {
	traceID     string
	rootTraceID string
}

type duplicateState struct {
	lastSeen   time.Time
	suppressed int
}

type traceContextCarrier interface {
	GetTraceID() string
	GetParentTraceID() string
}

type callerMeta struct {
	module string
	fn     string
	event  string
}

type messageStyle struct {
	status string
	detail string
}

func parseLogLevel(level string) zapcore.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug", "dev", "development", "test":
		return zapcore.DebugLevel
	case "info", "release", "prod", "production":
		return zapcore.InfoLevel
	case "warn", "warning":
		return zapcore.WarnLevel
	case "error":
		return zapcore.ErrorLevel
	case "fatal":
		return zapcore.FatalLevel
	default:
		return zapcore.InfoLevel
	}
}

func currentLogger() *zap.Logger {
	mu.RLock()
	l := logger
	mu.RUnlock()
	if l != nil {
		return l
	}

	InitLogger()

	mu.RLock()
	defer mu.RUnlock()
	return logger
}

func sugar() *zap.SugaredLogger {
	return currentLogger().Sugar()
}

func Shutdown(ctx context.Context) error {
	_ = ctx
	return currentLogger().Sync()
}

func BindTraceIds(traceID, rootTraceID string) func() {
	gid, ok := currentGoroutineID()
	if !ok {
		return func() {}
	}

	scope := traceScope{
		traceID:     normalizeTraceID(traceID),
		rootTraceID: strings.TrimSpace(rootTraceID),
	}

	prev, hadPrev := traceScopes.Load(gid)
	traceScopes.Store(gid, scope)

	return func() {
		if hadPrev {
			traceScopes.Store(gid, prev)
			return
		}
		traceScopes.Delete(gid)
	}
}

func BindContext(ctx context.Context) func() {
	scope := traceScopeFromContext(ctx)
	return BindTraceIds(scope.traceID, scope.rootTraceID)
}

type ContextLogger struct {
	logger *zap.Logger
}

func WithTraceId(traceID string) *ContextLogger {
	return &ContextLogger{
		logger: withTraceScope(currentLogger(), traceScope{
			traceID: normalizeTraceID(traceID),
		}),
	}
}

func WithTraceIds(traceID, rootTraceID string) *ContextLogger {
	return &ContextLogger{
		logger: withTraceScope(currentLogger(), traceScope{
			traceID:     normalizeTraceID(traceID),
			rootTraceID: strings.TrimSpace(rootTraceID),
		}),
	}
}

func WithContext(ctx context.Context) *ContextLogger {
	return &ContextLogger{
		logger: withTraceScope(currentLogger(), traceScopeFromContext(ctx)),
	}
}

// Zap returns the zap logger bound to the trace ids, for structured lines written directly by the caller.
func (cl *ContextLogger) Zap() *zap.Logger {
	return cl.logger.WithOptions(zap.AddCallerSkip(-1))
}

func (cl *ContextLogger) Infof(template string, args ...interface{}) {
	cl.logger.Sugar().Infof(template, args...)
}

func (cl *ContextLogger) Info(args ...interface{}) {
	cl.logger.Sugar().Info(args...)
}

func (cl *ContextLogger) Errorf(template string, args ...interface{}) {
	cl.logger.Sugar().Errorf(template, args...)
}

func (cl *ContextLogger) Error(args ...interface{}) {
	cl.logger.Sugar().Error(args...)
}

func (cl *ContextLogger) Warnf(template string, args ...interface{}) {
	cl.logger.Sugar().Warnf(template, args...)
}

func (cl *ContextLogger) Warn(args ...interface{}) {
	cl.logger.Sugar().Warn(args...)
}

func (cl *ContextLogger) Debugf(template string, args ...interface{}) {
	cl.logger.Sugar().Debugf(template, args...)
}

func (cl *ContextLogger) Debug(args ...interface{}) {
	cl.logger.Sugar().Debug(args...)
}

func (cl *ContextLogger) Fatalf(template string, args ...interface{}) {
	cl.logger.Sugar().Fatalf(template, args...)
}

func (cl *ContextLogger) Fatal(args ...interface{}) {
	cl.logger.Sugar().Fatal(args...)
}

// Logger returns the zap logger bound to the calling goroutine's trace ids, for structured lines
// (a stable message plus fields): log.Logger().Error("x failed", zap.String("post_id", id), ...).
func Logger() *zap.Logger {
	return withTraceScope(currentLogger(), currentTraceScope()).WithOptions(zap.AddCallerSkip(-1))
}

// ReplaceForTest installs l as the global logger (tests in other packages observe log lines with it) and returns a
// function that restores the previous logger.
func ReplaceForTest(l *zap.Logger) (restore func()) {
	mu.Lock()
	old := logger
	logger = l.WithOptions(zap.AddCallerSkip(1))
	mu.Unlock()
	return func() {
		mu.Lock()
		logger = old
		mu.Unlock()
	}
}

// Enabled reports whether lines of level are written, so that callers can skip building expensive log arguments.
func Enabled(level zapcore.Level) bool {
	return currentLogger().Core().Enabled(level)
}

// RecoveredPanic writes the ERROR line of a recovered panic, with the panic value and the stack of the panicking
// goroutine. Call it from the deferred function that called recover(); where names the recovered unit of work
// (e.g. "http handler", "presence dispatcher").
func RecoveredPanic(where string, recovered any) {
	withTraceScope(currentLogger(), currentTraceScope()).
		WithOptions(zap.AddStacktrace(zapcore.FatalLevel)). // the stack is added explicitly below
		Error("panic recovered",
			zap.String("where", where),
			zap.String("panic", logmask.Sanitize(fmt.Sprint(recovered))),
			zap.ByteString("stack", debug.Stack()),
		)
}

// CaptureTrace captures the calling goroutine's trace ids for work started with `go`, so that the lines written
// there carry the trace id of the request that started it:
//
//	bind := log.CaptureTrace()
//	go func() {
//		defer bind()()
//		...
//	}()
func CaptureTrace() func() func() {
	scope := currentTraceScope()
	return func() func() {
		return BindTraceIds(scope.traceID, scope.rootTraceID)
	}
}

// Limiter lets one line through per interval and counts the lines it held back, for lines that a dependency outage
// would otherwise repeat for every request or loop item.
type Limiter struct {
	mu         sync.Mutex
	interval   time.Duration
	last       time.Time
	suppressed int
	now        func() time.Time
}

// NewLimiter returns a Limiter that allows one line per interval.
func NewLimiter(interval time.Duration) *Limiter {
	return &Limiter{interval: interval, now: time.Now}
}

// Allow reports whether a line may be written now and, if so, how many lines were held back since the last one.
func (l *Limiter) Allow() (ok bool, suppressed int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if !l.last.IsZero() && now.Sub(l.last) < l.interval {
		l.suppressed++
		return false, 0
	}
	l.last = now
	suppressed = l.suppressed
	l.suppressed = 0
	return true, suppressed
}

func Fatalf(template string, args ...interface{}) {
	msg := logmask.Sanitize(fmt.Sprintf(template, safeArgs(args)...))
	withTraceScope(currentLogger(), currentTraceScope()).Sugar().Fatal(msg)
}

func Fatal(args ...interface{}) {
	withTraceScope(currentLogger(), currentTraceScope()).Sugar().Fatal(logmask.Sanitize(fmt.Sprint(safeArgs(args)...)))
}

func Error(args ...interface{}) {
	emitArgs(zapcore.ErrorLevel, args...)
}

func Errorf(template string, args ...interface{}) {
	emitf(zapcore.ErrorLevel, template, args...)
}

func Warnf(template string, args ...interface{}) {
	emitf(zapcore.WarnLevel, template, args...)
}

func Warn(args ...interface{}) {
	emitArgs(zapcore.WarnLevel, args...)
}

func Debugf(template string, args ...interface{}) {
	emitf(zapcore.DebugLevel, template, args...)
}

func Debug(args ...interface{}) {
	emitArgs(zapcore.DebugLevel, args...)
}

func Infof(template string, args ...interface{}) {
	emitf(zapcore.InfoLevel, template, args...)
}

func Info(args ...interface{}) {
	emitArgs(zapcore.InfoLevel, args...)
}

// emitf and emitArgs return before formatting, the goroutine id lookup, the stack walk and the dedupe lock when
// level is disabled, so DEBUG lines cost next to nothing at INFO.
func emitf(level zapcore.Level, template string, args ...interface{}) {
	if !currentLogger().Core().Enabled(level) {
		return
	}
	emit(level, fmt.Sprintf(template, safeArgs(args)...))
}

func emitArgs(level zapcore.Level, args ...interface{}) {
	if !currentLogger().Core().Enabled(level) {
		return
	}
	emit(level, fmt.Sprint(safeArgs(args)...))
}

// safeArgs replaces every error argument by logmask.Error(err): a database connection error loses its user, database
// and host while it still has its type; the formatted message is sanitised again as text by emit.
func safeArgs(args []interface{}) []interface{} {
	var out []interface{}
	for i, a := range args {
		err, ok := a.(error)
		if !ok || err == nil {
			continue
		}
		if out == nil {
			out = append([]interface{}(nil), args...)
		}
		out[i] = logmask.Error(err)
	}
	if out == nil {
		return args
	}
	return out
}

func emit(level zapcore.Level, msg string) {
	scope := currentTraceScope()
	meta := callerMetaFromStack()
	normalized := normalizeMessage(meta, logmask.Sanitize(msg))
	styled := normalizeMessageStyle(level, normalized)
	formatted := formatStyledMessage(styled)

	deduped, shouldLog := dedupeIfNeeded(level, scope.traceID, meta.module, meta.event, formatted)
	if !shouldLog {
		return
	}

	l := withTraceScope(currentLogger(), scope).With(
		zap.String(ModuleKey, meta.module),
		zap.String(FunctionKey, meta.fn),
		zap.String(EventKey, meta.event),
		zap.String(StatusKey, styled.status),
	).WithOptions(zap.AddCallerSkip(2))

	switch level {
	case zapcore.DebugLevel:
		l.Debug(deduped)
	case zapcore.InfoLevel:
		l.Info(deduped)
	case zapcore.WarnLevel:
		l.Warn(deduped)
	case zapcore.ErrorLevel:
		l.Error(deduped)
	case zapcore.FatalLevel:
		l.Fatal(deduped)
	default:
		l.Info(deduped)
	}
}

func currentTraceScope() traceScope {
	gid, ok := currentGoroutineID()
	if !ok {
		return traceScope{traceID: fallbackTraceID}
	}

	v, ok := traceScopes.Load(gid)
	if !ok {
		return traceScope{traceID: fallbackTraceID}
	}

	scope, ok := v.(traceScope)
	if !ok {
		return traceScope{traceID: fallbackTraceID}
	}

	scope.traceID = normalizeTraceID(scope.traceID)
	scope.rootTraceID = strings.TrimSpace(scope.rootTraceID)
	return scope
}

func traceScopeFromContext(ctx context.Context) traceScope {
	if ctx == nil {
		return traceScope{traceID: fallbackTraceID}
	}

	carrier, ok := any(ctx).(traceContextCarrier)
	if !ok {
		return traceScope{traceID: fallbackTraceID}
	}

	return traceScope{
		traceID:     normalizeTraceID(carrier.GetTraceID()),
		rootTraceID: strings.TrimSpace(carrier.GetParentTraceID()),
	}
}

func withTraceScope(base *zap.Logger, scope traceScope) *zap.Logger {
	traceID := normalizeTraceID(scope.traceID)
	if strings.TrimSpace(scope.rootTraceID) == "" {
		return base.With(zap.String(OtelTraceIDKey, traceID))
	}
	return base.With(
		zap.String(OtelTraceIDKey, traceID),
		zap.String(OtelRootTraceIDKey, strings.TrimSpace(scope.rootTraceID)),
	)
}

func normalizeTraceID(traceID string) string {
	if strings.TrimSpace(traceID) == "" {
		return fallbackTraceID
	}
	return strings.TrimSpace(traceID)
}

func dedupeIfNeeded(level zapcore.Level, traceID, module, event, msg string) (string, bool) {
	// Keep warning/error/fatal complete to avoid hiding important signals.
	if level >= zapcore.WarnLevel {
		return msg, true
	}

	now := time.Now()
	key := fmt.Sprintf("%s|%s|%s|%s|%s", level.String(), traceID, module, event, msg)

	duplicateMu.Lock()
	defer duplicateMu.Unlock()

	if lastDuplicateCleanup.IsZero() || now.Sub(lastDuplicateCleanup) >= cleanupInterval {
		cleanupDuplicateStateLocked(now)
		lastDuplicateCleanup = now
	}

	st, ok := duplicateByMessage[key]
	if !ok {
		duplicateByMessage[key] = duplicateState{lastSeen: now}
		return msg, true
	}

	if now.Sub(st.lastSeen) <= duplicateWindow {
		st.lastSeen = now
		st.suppressed++
		duplicateByMessage[key] = st
		return "", false
	}

	if st.suppressed > 0 {
		msg = fmt.Sprintf("%s [suppressed_duplicates=%d]", msg, st.suppressed)
		st.suppressed = 0
	}

	st.lastSeen = now
	duplicateByMessage[key] = st
	return msg, true
}

func callerMetaFromStack() callerMeta {
	pcs := make([]uintptr, 12)
	n := runtime.Callers(4, pcs)
	if n == 0 {
		return callerMeta{module: "system", fn: "unknown"}
	}

	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		fn := strings.TrimSpace(frame.Function)
		if fn == "" {
			if !more {
				break
			}
			continue
		}
		if strings.Contains(fn, "/internal/pkg/log.") {
			if !more {
				break
			}
			continue
		}

		return callerMeta{
			module: detectModuleByFunction(fn),
			fn:     fn,
			event:  extractEventName(fn),
		}
	}

	return callerMeta{module: "system", fn: "unknown", event: "unknown"}
}

func detectModuleByFunction(fn string) string {
	switch {
	case strings.Contains(fn, "/internal/controller/"):
		return "controller"
	case strings.Contains(fn, "/internal/repo/"):
		return "repo"
	case strings.Contains(fn, "/internal/service/"):
		return "service"
	default:
		return "system"
	}
}

func extractEventName(fn string) string {
	name := fn

	if idx := strings.LastIndex(name, "/"); idx >= 0 && idx+1 < len(name) {
		name = name[idx+1:]
	}
	if idx := strings.LastIndex(name, "."); idx >= 0 && idx+1 < len(name) {
		name = name[idx+1:]
	}

	name = strings.TrimSpace(strings.TrimSuffix(name, "-fm"))
	if name == "" {
		return "unknown"
	}
	return name
}

func normalizeMessage(meta callerMeta, msg string) string {
	if strings.TrimSpace(msg) == "" {
		return "empty message"
	}

	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\t", " ")
	msg = strings.Join(strings.Fields(msg), " ")
	msg = strings.TrimSpace(msg)
	msg = strings.TrimLeft(msg, "✅❌⚠️ ")

	event := strings.TrimSpace(meta.event)
	if event != "" && event != "unknown" {
		for _, prefix := range []string{
			event + ":",
			event + " -",
			strings.ToLower(event) + ":",
			strings.ToLower(event) + " -",
		} {
			if strings.HasPrefix(msg, prefix) {
				msg = strings.TrimSpace(strings.TrimPrefix(msg, prefix))
			}
		}
	}

	if msg == "" {
		return "empty message"
	}
	return msg
}

func normalizeMessageStyle(level zapcore.Level, detail string) messageStyle {
	status := defaultStatusByLevel(level)
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return messageStyle{status: status, detail: "empty message"}
	}

	// Accept old style prefixes such as "[START]" / "SUCCESS:" / "FAILED -"
	for {
		changed := false
		if strings.HasPrefix(detail, "[") {
			if end := strings.Index(detail, "]"); end > 1 {
				token := strings.ToLower(strings.TrimSpace(detail[1:end]))
				if mapped, ok := mapStatusToken(token); ok {
					status = mapped
					detail = strings.TrimSpace(detail[end+1:])
					detail = strings.TrimLeft(detail, ":- ")
					changed = true
				}
			}
		}

		token, remainder, ok := splitLeadingToken(detail)
		if ok {
			trimmedRemainder := strings.TrimSpace(remainder)
			if mapped, hit := mapStatusToken(token); hit && (strings.HasPrefix(trimmedRemainder, ":") || strings.HasPrefix(trimmedRemainder, "-")) {
				trimmed := strings.TrimLeft(trimmedRemainder, ":- ")
				if trimmed != "" {
					status = mapped
					detail = trimmed
					changed = true
				}
			}
		}

		if !changed {
			break
		}
		if detail == "" {
			detail = "empty message"
			break
		}
	}

	return messageStyle{
		status: status,
		detail: detail,
	}
}

func formatStyledMessage(styled messageStyle) string {
	status := strings.TrimSpace(styled.status)
	if status == "" {
		status = "info"
	}

	detail := strings.TrimSpace(styled.detail)
	if detail == "" {
		detail = "empty message"
	}
	return fmt.Sprintf("%s: %s", status, detail)
}

func defaultStatusByLevel(level zapcore.Level) string {
	switch level {
	case zapcore.DebugLevel:
		return "debug"
	case zapcore.InfoLevel:
		return "info"
	case zapcore.WarnLevel:
		return "warning"
	case zapcore.ErrorLevel:
		return "error"
	case zapcore.FatalLevel:
		return "failed"
	default:
		return "info"
	}
}

func mapStatusToken(token string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "start", "started", "begin", "beginning":
		return "start", true
	case "success", "successful", "done", "completed", "complete", "ok":
		return "success", true
	case "fail", "failed", "failure":
		return "failed", true
	case "error", "err":
		return "error", true
	case "warn", "warning":
		return "warning", true
	case "skip", "skipped":
		return "skipped", true
	case "debug":
		return "debug", true
	case "info":
		return "info", true
	default:
		return "", false
	}
}

func splitLeadingToken(s string) (token, remainder string, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", false
	}

	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			continue
		case r == '_':
			continue
		default:
			if i == 0 {
				return "", "", false
			}
			return strings.ToLower(s[:i]), s[i:], true
		}
	}

	return strings.ToLower(s), "", true
}

func cleanupDuplicateStateLocked(now time.Time) {
	for key, st := range duplicateByMessage {
		if now.Sub(st.lastSeen) > duplicateTTL {
			delete(duplicateByMessage, key)
		}
	}

	if len(duplicateByMessage) <= maxDuplicateKeys {
		return
	}

	// Degrade gracefully if message cardinality is too high.
	duplicateByMessage = make(map[string]duplicateState, maxDuplicateKeys/2)
}

func currentGoroutineID() (uint64, bool) {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	if n <= 0 {
		return 0, false
	}

	line := strings.TrimPrefix(string(buf[:n]), "goroutine ")
	end := strings.IndexByte(line, ' ')
	if end <= 0 {
		return 0, false
	}

	id, err := strconv.ParseUint(line[:end], 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}
