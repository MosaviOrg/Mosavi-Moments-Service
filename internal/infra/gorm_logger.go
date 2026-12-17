package infra

import (
	"context"
	"errors"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	gormSlowThreshold = 200 * time.Millisecond
	// gormSlowLogInterval bounds the slow-statement WARN lines: one per interval, with the number held back.
	gormSlowLogInterval = 10 * time.Second
)

// gormLogger writes gorm's lines through the service logger (same format, level and trace id as the rest):
//   - a failed statement at DEBUG: the error is returned to the caller, which logs it where it is handled;
//     "record not found" is an answer, not a failure, and is not logged at all;
//   - a slow statement at WARN, at most one line per gormSlowLogInterval;
//   - every statement at DEBUG when gorm's level is Info.
//
// SQL is written with placeholders only (ParamsFilter drops the bound values).
type gormLogger struct {
	level         logger.LogLevel
	slowThreshold time.Duration
	slowLimiter   *log.Limiter
}

func newGormLogger() *gormLogger {
	return &gormLogger{
		level:         logger.Warn,
		slowThreshold: gormSlowThreshold,
		slowLimiter:   log.NewLimiter(gormSlowLogInterval),
	}
}

func (g *gormLogger) LogMode(level logger.LogLevel) logger.Interface {
	c := *g
	c.level = level
	return &c
}

func (g *gormLogger) Info(_ context.Context, msg string, args ...interface{}) {
	if g.level >= logger.Info {
		log.Infof("gorm: "+msg, args...)
	}
}

func (g *gormLogger) Warn(_ context.Context, msg string, args ...interface{}) {
	if g.level >= logger.Warn {
		log.Warnf("gorm: "+msg, args...)
	}
}

func (g *gormLogger) Error(_ context.Context, msg string, args ...interface{}) {
	if g.level >= logger.Error {
		log.Errorf("gorm: "+msg, args...)
	}
}

// ParamsFilter keeps bound values out of the logged SQL (gorm calls it before building the SQL text of a line).
func (g *gormLogger) ParamsFilter(_ context.Context, sql string, _ ...interface{}) (string, []interface{}) {
	return sql, nil
}

func (g *gormLogger) Trace(_ context.Context, begin time.Time, fc func() (sql string, rowsAffected int64), err error) {
	if g.level <= logger.Silent {
		return
	}
	elapsed := time.Since(begin)
	switch {
	case err != nil:
		if errors.Is(err, gorm.ErrRecordNotFound) || !log.Enabled(zapcore.DebugLevel) {
			return
		}
		sql, rows := fc()
		log.Debugf("sql failed: elapsed=%s, rows=%d, sql=%s: %v", elapsed, rows, sql, err)
	case g.slowThreshold > 0 && elapsed > g.slowThreshold && g.level >= logger.Warn:
		ok, suppressed := g.slowLimiter.Allow()
		if !ok {
			return
		}
		sql, rows := fc()
		log.Warnf("slow sql: elapsed=%s, threshold=%s, rows=%d, held_back=%d, sql=%s", elapsed, g.slowThreshold, rows, suppressed, sql)
	case g.level >= logger.Info && log.Enabled(zapcore.DebugLevel):
		sql, rows := fc()
		log.Debugf("sql: elapsed=%s, rows=%d, sql=%s", elapsed, rows, sql)
	}
}
