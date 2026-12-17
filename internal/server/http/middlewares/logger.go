package middlewares

import (
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/response"
	"github.com/gin-contrib/requestid"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		traceID := requestid.Get(c)
		if traceID == "" {
			traceID = c.GetHeader("X-Request-ID")
		}
		rootTraceID := c.GetHeader("Root-Trace-Id")
		unbind := log.BindTraceIds(traceID, rootTraceID)
		defer unbind()

		start := time.Now()

		c.Next()

		duration := time.Since(start)

		// One DEBUG line per request: failures are logged once by response.Error (ERROR for a server fault) and
		// panics by the recovery handler, so nothing per request is written at the production level.
		l := log.WithTraceIds(traceID, rootTraceID).Zap()
		if ce := l.Check(zapcore.DebugLevel, "request"); ce != nil {
			code, _ := c.Get(response.CodeKey)
			ce.Write(
				zap.Int("status", c.Writer.Status()),
				zap.Any("code", code),
				zap.String("method", c.Request.Method),
				zap.String("route", c.FullPath()),
				zap.String("path", c.Request.URL.Path),
				zap.Duration("elapsed", duration),
				zap.Int64("content_length", c.Request.ContentLength),
				zap.String("errors", c.Errors.ByType(gin.ErrorTypePrivate).String()),
			)
		}
	}
}
