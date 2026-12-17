package log

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// observe installs an observer core at level and restores the default logger afterwards.
func observe(t *testing.T, level zapcore.Level) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(level)
	install(zap.New(core, zap.AddCaller(), zap.AddCallerSkip(1), zap.AddStacktrace(stackLevels)))
	t.Cleanup(func() { InitLogger() })
	return logs
}

func TestSetupLevel(t *testing.T) {
	t.Cleanup(func() { InitLogger() })
	cases := []struct {
		env, level string
		want       zapcore.Level
		wantErr    bool
	}{
		{"release", "", zapcore.InfoLevel, false},
		{"debug", "", zapcore.DebugLevel, false},
		{"test", "", zapcore.DebugLevel, false},
		{"", "", zapcore.InfoLevel, false},
		{"release", "debug", zapcore.DebugLevel, false},
		{"release", "WARN", zapcore.WarnLevel, false},
		{"debug", "error", zapcore.ErrorLevel, false},
		{"release", "verbose", zapcore.InfoLevel, true},
		{"debug", "fatal", zapcore.DebugLevel, true},
	}
	for _, tc := range cases {
		got, err := Setup(tc.env, tc.level)
		if got != tc.want || (err != nil) != tc.wantErr {
			t.Errorf("Setup(%q, %q) = %s, %v; want %s, error %v", tc.env, tc.level, got, err, tc.want, tc.wantErr)
		}
		if !currentLogger().Core().Enabled(tc.want) || (tc.want > zapcore.DebugLevel && currentLogger().Core().Enabled(tc.want-1)) {
			t.Errorf("Setup(%q, %q): logger level is not %s", tc.env, tc.level, tc.want)
		}
	}
}

func TestReleaseWritesJSON(t *testing.T) {
	if isConsoleEnv("release") || isConsoleEnv("") || !isConsoleEnv("debug") || !isConsoleEnv("test") {
		t.Fatal("release must write JSON, debug / test the console format")
	}
	cfg := newConfig(zapcore.InfoLevel, false)
	if cfg.Encoding != "json" || cfg.DisableStacktrace || cfg.Sampling != nil {
		t.Fatalf("release config: encoding=%s disableStacktrace=%v sampling=%v", cfg.Encoding, cfg.DisableStacktrace, cfg.Sampling)
	}
	var buf bytes.Buffer
	zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(cfg.EncoderConfig), zapcore.AddSync(&buf), cfg.Level)).
		Info("line", zap.String("k", "v"))
	var obj map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &obj); err != nil {
		t.Fatalf("not JSON: %s", buf.String())
	}
	if obj["msg"] != "line" || obj["level"] != "info" || obj["k"] != "v" || obj["time"] == nil {
		t.Fatalf("JSON line = %v", obj)
	}
	if c := newConfig(zapcore.DebugLevel, true); c.Encoding != "console" {
		t.Fatalf("debug config encoding = %s", c.Encoding)
	}
}

type countingStringer struct{ n *int }

func (c countingStringer) String() string { *c.n++; return "x" }

func TestDisabledLevelIsNotFormatted(t *testing.T) {
	logs := observe(t, zapcore.InfoLevel)
	n := 0
	Debugf("value %s", countingStringer{&n})
	Debug(countingStringer{&n})
	if n != 0 {
		t.Fatalf("a disabled DEBUG line was formatted %d times", n)
	}
	Infof("value %s", countingStringer{&n})
	if n != 1 || logs.Len() != 1 {
		t.Fatalf("INFO line: formatted %d times, %d entries", n, logs.Len())
	}
}

func TestMessagesAreSanitised(t *testing.T) {
	logs := observe(t, zapcore.DebugLevel)
	Errorf("query failed: dial tcp 10.0.0.7:5432: connect: connection refused")
	entries := logs.All()
	if len(entries) != 1 {
		t.Fatalf("%d entries", len(entries))
	}
	if msg := entries[0].Message; strings.Contains(msg, "10.0.0.7") || !strings.Contains(msg, "<addr>") {
		t.Fatalf("address not masked: %q", msg)
	}
}

func TestRecoveredPanicHasStack(t *testing.T) {
	logs := observe(t, zapcore.DebugLevel)
	func() {
		defer func() {
			if r := recover(); r != nil {
				RecoveredPanic("unit test", r)
			}
		}()
		panic("boom at 10.1.1.1:80")
	}()
	entries := logs.All()
	if len(entries) != 1 || entries[0].Level != zapcore.ErrorLevel || entries[0].Message != "panic recovered" {
		t.Fatalf("entries = %+v", entries)
	}
	fields := entries[0].ContextMap()
	if fields["where"] != "unit test" {
		t.Errorf("where = %v", fields["where"])
	}
	if p, _ := fields["panic"].(string); strings.Contains(p, "10.1.1.1") || !strings.Contains(p, "boom") {
		t.Errorf("panic = %q", p)
	}
	stack, _ := fields["stack"].(string)
	if !strings.Contains(stack, "TestRecoveredPanicHasStack") {
		t.Errorf("stack does not show the panicking function: %q", stack)
	}
	if entries[0].Stack != "" {
		t.Errorf("the automatic stack trace must not be added twice")
	}
}

func TestCaptureTrace(t *testing.T) {
	logs := observe(t, zapcore.DebugLevel)
	unbind := BindTraceIds("trace-1", "root-1")
	bind := CaptureTrace()
	unbind()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer bind()()
		Infof("in goroutine")
	}()
	wg.Wait()
	Infof("after")

	entries := logs.All()
	if len(entries) != 2 {
		t.Fatalf("%d entries", len(entries))
	}
	if got := entries[0].ContextMap()[OtelTraceIDKey]; got != "trace-1" {
		t.Errorf("goroutine trace id = %v, want trace-1", got)
	}
	if got := entries[0].ContextMap()[OtelRootTraceIDKey]; got != "root-1" {
		t.Errorf("goroutine root trace id = %v, want root-1", got)
	}
	if got := entries[1].ContextMap()[OtelTraceIDKey]; got != fallbackTraceID {
		t.Errorf("caller trace id after unbind = %v, want %s", got, fallbackTraceID)
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(time.Minute)
	l.now = func() time.Time { return now }

	if ok, n := l.Allow(); !ok || n != 0 {
		t.Fatalf("first: %v %d", ok, n)
	}
	for i := 0; i < 3; i++ {
		now = now.Add(10 * time.Second)
		if ok, _ := l.Allow(); ok {
			t.Fatalf("allowed inside the interval")
		}
	}
	now = now.Add(time.Minute)
	if ok, n := l.Allow(); !ok || n != 3 {
		t.Fatalf("after the interval: %v %d, want true 3", ok, n)
	}
	now = now.Add(2 * time.Minute)
	if ok, n := l.Allow(); !ok || n != 0 {
		t.Fatalf("next: %v %d, want true 0", ok, n)
	}
}

func TestLoggerReportsTheDirectCaller(t *testing.T) {
	logs := observe(t, zapcore.DebugLevel)
	Logger().Info("direct")
	WithTraceIds("t", "").Zap().Info("ctx")
	for _, e := range logs.All() {
		if !strings.HasSuffix(e.Caller.File, "logger_test.go") {
			t.Errorf("%q: caller = %s, want logger_test.go", e.Message, e.Caller.File)
		}
	}
}

func TestStackOnErrorOnly(t *testing.T) {
	logs := observe(t, zapcore.DebugLevel)
	Warnf("degraded")
	Errorf("failed")
	entries := logs.All()
	if len(entries) != 2 || entries[0].Stack != "" || entries[1].Stack == "" {
		t.Fatalf("WARN must have no stack, ERROR must have one: %+v", entries)
	}
	for _, l := range []zapcore.Level{zapcore.DebugLevel, zapcore.InfoLevel, zapcore.WarnLevel, zapcore.FatalLevel} {
		if stackLevels.Enabled(l) {
			t.Errorf("stack trace enabled for %s", l)
		}
	}
}

// Every error argument of the package functions is reduced by logmask.Error while it still has its type: a database
// connection error loses its user, database and host.
func TestErrorArgumentsAreSanitised(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := pgconn.Connect(ctx, "postgres://testuser-y2:secret@localhost:1/dbname-y2?connect_timeout=3&sslmode=disable")
	if err == nil {
		t.Skip("something listens on port 1")
	}
	logs := observe(t, zapcore.DebugLevel)
	wrapped := fmt.Errorf("query posts: %w", err)
	Errorf("load failed: %v", wrapped)
	Warn("load failed: ", wrapped)
	for _, e := range logs.All() {
		for _, leak := range []string{"testuser-y2", "dbname-y2", "secret", "localhost", "127.0.0.1", "::1"} {
			if strings.Contains(e.Message, leak) {
				t.Errorf("%q leaks %q", e.Message, leak)
			}
		}
		if !strings.Contains(e.Message, "failed to connect to the database") {
			t.Errorf("%q: the failure must stay readable", e.Message)
		}
	}
	if logs.Len() != 2 {
		t.Fatalf("%d entries", logs.Len())
	}

	// Other arguments are untouched and the caller's slice is not modified.
	args := []interface{}{errors.New("x"), "y"}
	_ = safeArgs(args)
	if _, ok := args[0].(error); !ok {
		t.Fatal("safeArgs modified the caller's slice")
	}
}
