package infra

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func observeLogs(t *testing.T, level zapcore.Level) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(level)
	t.Cleanup(log.ReplaceForTest(zap.New(core)))
	return logs
}

func sqlFn() (string, int64) { return "SELECT * FROM posts WHERE id = $1", 0 }

func TestGormLoggerRecordNotFoundIsSilent(t *testing.T) {
	logs := observeLogs(t, zapcore.DebugLevel)
	newGormLogger().Trace(context.Background(), time.Now(), sqlFn, gorm.ErrRecordNotFound)
	if logs.Len() != 0 {
		t.Fatalf("record not found logged: %+v", logs.All())
	}
}

func TestGormLoggerFailedStatementAtDebug(t *testing.T) {
	logs := observeLogs(t, zapcore.InfoLevel)
	g := newGormLogger()
	g.Trace(context.Background(), time.Now(), sqlFn, errors.New("relation does not exist"))
	if logs.Len() != 0 {
		t.Fatalf("failed statement written at INFO: %+v", logs.All())
	}

	logs = observeLogs(t, zapcore.DebugLevel)
	g.Trace(context.Background(), time.Now(), sqlFn, errors.New("relation does not exist"))
	if logs.Len() != 1 || logs.All()[0].Level != zapcore.DebugLevel {
		t.Fatalf("entries = %+v", logs.All())
	}
}

func TestGormLoggerSlowStatementRateLimited(t *testing.T) {
	logs := observeLogs(t, zapcore.InfoLevel)
	g := newGormLogger()
	slowStart := time.Now().Add(-time.Second)
	for i := 0; i < 5; i++ {
		g.Trace(context.Background(), slowStart, sqlFn, nil)
	}
	if logs.Len() != 1 || logs.All()[0].Level != zapcore.WarnLevel {
		t.Fatalf("want one WARN for five slow statements, got %+v", logs.All())
	}
	// A fast statement writes nothing at INFO.
	g.Trace(context.Background(), time.Now(), sqlFn, nil)
	if logs.Len() != 1 {
		t.Fatalf("fast statement logged: %+v", logs.All())
	}
	if g.LogMode(logger.Silent).(*gormLogger).level != logger.Silent || g.level != logger.Warn {
		t.Fatal("LogMode must return a copy with the new level")
	}
}

func TestGormLoggerDropsBoundValues(t *testing.T) {
	sql, vars := newGormLogger().ParamsFilter(context.Background(), "SELECT $1", "secret")
	if sql != "SELECT $1" || vars != nil {
		t.Fatalf("ParamsFilter = %q, %v", sql, vars)
	}
}
