package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// A panicking handler is answered with 500, the process keeps running and the panic is logged once at ERROR with
// its stack and the request's trace id.
func TestRecoveredHandlerPanic(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	t.Cleanup(log.ReplaceForTest(zap.New(core)))

	engine := Create(config.Env{Basic: config.Basic{Env: gin.TestMode}})
	engine.GET("/boom", func(*gin.Context) { panic("boom") })

	req := httptest.NewRequest(http.MethodGet, "/boom", nil)
	req.Header.Set("X-Request-ID", "req-123")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	entries := logs.FilterMessage("panic recovered").All()
	if len(entries) != 1 || entries[0].Level != zapcore.ErrorLevel {
		t.Fatalf("panic entries = %+v", logs.All())
	}
	f := entries[0].ContextMap()
	if f["panic"] != "boom" || f["where"] != "http handler GET /boom" || f[log.OtelTraceIDKey] != "req-123" {
		t.Errorf("fields = %v", f)
	}
	if stack, _ := f["stack"].(string); !strings.Contains(stack, "TestRecoveredHandlerPanic") {
		t.Errorf("stack does not show the handler: %q", stack)
	}
}
