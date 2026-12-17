package log

import (
	"errors"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Go-Common/logsink"
	"go.uber.org/zap/zapcore"
)

// KV is the leveled logger handed to Go-Common packages: the configured level applies, the key/value pairs become
// fields, the caller is the line that logged, error values are sanitised, and ERROR lines get exactly one stack.
func TestKVLevelsFieldsCallerAndStack(t *testing.T) {
	logs := observe(t, zapcore.InfoLevel)
	defer BindTraceIds("t-kv", "")()

	var kv logsink.Logger = KV()
	kv.Debug("kv debug hidden", "k", 1)
	kv.Warn("kv warn", "service", "moments", "err", errors.New("dial tcp 10.9.8.7:6379: connection refused"))
	kv.Error("kv error", "id", "1-0")
	kv.Error("kv panic", "panic", "boom", "stack", "goroutine 1 [running]")

	entries := logs.All()
	if len(entries) != 3 {
		t.Fatalf("want 3 entries (debug dropped at info), got %d: %+v", len(entries), entries)
	}
	warn := entries[0]
	fields := warn.ContextMap()
	if warn.Level != zapcore.WarnLevel || warn.Message != "kv warn" || fields["service"] != "moments" || fields["trace.id"] != "t-kv" {
		t.Errorf("warn entry = %+v %v", warn, fields)
	}
	if e, _ := fields["err"].(string); strings.Contains(e, "10.9.8.7") || !strings.Contains(e, "connection refused") {
		t.Errorf("error value not sanitised: %q", e)
	}
	if warn.Stack != "" {
		t.Errorf("WARN must not carry a stack trace")
	}
	if entries[1].Level != zapcore.ErrorLevel || entries[1].Stack == "" {
		t.Errorf("ERROR must carry a stack trace: %+v", entries[1])
	}
	if entries[2].Stack != "" || entries[2].ContextMap()["stack"] != "goroutine 1 [running]" {
		t.Errorf("a line with its own stack must not get a second one: %+v", entries[2])
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Caller.File, "kv_test.go") {
			t.Errorf("%q: caller = %s, want kv_test.go", e.Message, e.Caller.File)
		}
	}
}
