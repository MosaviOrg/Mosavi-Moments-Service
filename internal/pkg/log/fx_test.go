package log

import (
	"errors"
	"strings"
	"testing"

	"go.uber.org/fx/fxevent"
	"go.uber.org/zap/zapcore"
)

// fx events go through the service logger: wiring events at DEBUG, failures at ERROR with a sanitised error.
func TestFxLoggerLevelsAndSanitisedErrors(t *testing.T) {
	logs := observe(t, zapcore.InfoLevel)
	l := FxLogger()
	l.LogEvent(&fxevent.Provided{ConstructorName: "infra.NewRedis()", OutputTypeNames: []string{"*infra.Redis"}})
	l.LogEvent(&fxevent.Invoked{FunctionName: "server.Run()", Err: errors.New("connect postgres://" + "mouser:" + "pw-x9@10.9.8.7:5432/moments failed")})

	entries := logs.All()
	if len(entries) != 1 {
		t.Fatalf("want only the failure at info (wiring events are DEBUG), got %d: %+v", len(entries), entries)
	}
	e := entries[0]
	fields := e.ContextMap()
	if e.Level != zapcore.ErrorLevel || e.Message != "fx: invoke failed" || fields["function"] != "server.Run()" {
		t.Errorf("failure entry = %+v %v", e, fields)
	}
	if s, _ := fields["error"].(string); s == "" || strings.Contains(s, "pw-x9") || strings.Contains(s, "10.9.8.7") {
		t.Errorf("error not sanitised: %q", s)
	}

	debug := observe(t, zapcore.DebugLevel)
	FxLogger().LogEvent(&fxevent.Provided{ConstructorName: "infra.NewRedis()", OutputTypeNames: []string{"*infra.Redis"}})
	if debug.FilterMessage("fx: provided").Len() != 1 {
		t.Errorf("wiring event missing at debug: %+v", debug.All())
	}
}
