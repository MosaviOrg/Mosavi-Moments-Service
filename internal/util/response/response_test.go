package response

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

const testPubkey = "5c1e9a7b3d2f4e6a8b0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0e1f2a"

func TestLevelFor(t *testing.T) {
	if LevelFor(xerror.ErrInternalServerError.Code) != zapcore.ErrorLevel ||
		LevelFor(xerror.ErrPostsCreateFailed.Code) != zapcore.ErrorLevel {
		t.Error("server faults must be logged at ERROR")
	}
	if LevelFor(xerror.ErrPostsEventNotFound.Code) != zapcore.DebugLevel ||
		LevelFor(xerror.ErrRequestParamsValidateError.Code) != zapcore.DebugLevel ||
		LevelFor(xerror.ErrInteractionsPermissionDenied.Code) != zapcore.DebugLevel {
		t.Error("client errors must be logged at DEBUG")
	}
}

// answer runs Error for err in a request to route and returns the log entries and the app code.
func answer(t *testing.T, level zapcore.Level, err error) ([]observer.LoggedEntry, any) {
	t.Helper()
	core, logs := observer.New(level)
	restore := log.ReplaceForTest(zap.New(core))
	t.Cleanup(restore)

	gin.SetMode(gin.TestMode)
	var code any
	engine := gin.New()
	engine.GET("/v1/moments/posts/:postId", func(c *gin.Context) {
		Error(c, err)
		code, _ = c.Get(CodeKey)
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/moments/posts/abc", nil)
	req.Header.Set("pubkey", testPubkey)
	engine.ServeHTTP(httptest.NewRecorder(), req)
	return logs.All(), code
}

func TestErrorLogsServerFaultOnceAtError(t *testing.T) {
	cause := errors.New("dial tcp 10.0.0.9:5432: connect: connection refused")
	entries, code := answer(t, zapcore.DebugLevel, xerror.Wrap(xerror.ErrPostsCreateFailed, cause))
	if len(entries) != 1 {
		t.Fatalf("%d entries, want 1", len(entries))
	}
	e := entries[0]
	f := e.ContextMap()
	if e.Level != zapcore.ErrorLevel || e.Message != "request failed" {
		t.Fatalf("entry = %s %q", e.Level, e.Message)
	}
	if f["code"] != int64(xerror.ErrPostsCreateFailed.Code) || f["route"] != "GET /v1/moments/posts/:postId" {
		t.Errorf("fields = %v", f)
	}
	if f["pubkey"] != "5c1e...1f2a" {
		t.Errorf("pubkey = %v, want the masked form", f["pubkey"])
	}
	errText, _ := f["error"].(string)
	if !strings.Contains(errText, "connection refused") || strings.Contains(errText, "10.0.0.9") {
		t.Errorf("error = %q: want the cause without the address", errText)
	}
	if code != xerror.ErrPostsCreateFailed.Code {
		t.Errorf("app code in the context = %v", code)
	}
}

func TestErrorPlainErrorIsInternal(t *testing.T) {
	entries, code := answer(t, zapcore.DebugLevel, errors.New("unexpected"))
	if len(entries) != 1 || entries[0].Level != zapcore.ErrorLevel || code != xerror.ErrInternalServerError.Code {
		t.Fatalf("entries = %+v, code = %v", entries, code)
	}
}

func TestErrorLogsClientErrorAtDebug(t *testing.T) {
	entries, code := answer(t, zapcore.DebugLevel, xerror.ErrPostsEventNotFound)
	if len(entries) != 1 || entries[0].Level != zapcore.DebugLevel || entries[0].Message != "request refused" {
		t.Fatalf("entries = %+v", entries)
	}
	if code != xerror.ErrPostsEventNotFound.Code {
		t.Errorf("app code = %v", code)
	}

	// Not written at the production level.
	if entries, _ := answer(t, zapcore.InfoLevel, xerror.ErrPostsEventNotFound); len(entries) != 0 {
		t.Fatalf("client error written at INFO: %+v", entries)
	}

	// Client input quoted in the error is bounded.
	long := xerror.Wrap(xerror.ErrRequestParamsValidateError, errors.New(strings.Repeat("x", 1000)))
	entries, _ = answer(t, zapcore.DebugLevel, long)
	if text, _ := entries[0].ContextMap()["error"].(string); len(text) > maxLoggedClientError+3 {
		t.Fatalf("client error text not bounded: %d bytes", len(text))
	}
}
