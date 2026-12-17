package http

import (
	"net/http"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/server/http/middlewares"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/gin-contrib/cors"
	"github.com/gin-contrib/gzip"
	"github.com/gin-contrib/requestid"
	"github.com/gin-gonic/gin"
)

func Create(config config.Env) *gin.Engine {
	httpTimeouts := constant.GetHTTPTimeouts()
	corsConfig := cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Authorization", "Origin", "Content-Type", "Accept", "Pubkey", "X-Custom-Header"},
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: true,
		MaxAge:           time.Duration(httpTimeouts.CacheMaxAge) * time.Hour,
	})

	gin.SetMode(config.Basic.Env)
	// gin.Default() would install gin.Logger() (prints the client IP and the query string) and gin.Recovery()
	// (dumps the request headers). Use a recovery handler that logs only the panic value and the stack;
	// requests are logged by middlewares.Logger.
	engine := gin.New()
	engine.Use(gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, recovered interface{}) {
		// The access-log middleware has unbound the trace ids while the panic unwound: bind them again for this line.
		defer log.BindTraceIds(requestid.Get(c), c.GetHeader("Root-Trace-Id"))()
		log.RecoveredPanic("http handler "+c.Request.Method+" "+c.FullPath(), recovered)
		c.AbortWithStatus(http.StatusInternalServerError)
	}))
	engine.Use(requestid.New())
	engine.Use(middlewares.Logger())
	engine.Use(corsConfig)
	engine.Use(gzip.Gzip(
		gzip.DefaultCompression,
		gzip.WithExcludedPaths([]string{"/chat-call/ws/internal"}),
	))

	engine.GET("/health", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	// Serve the OpenAPI document (read from ./docs relative to the working directory), without caching
	engine.GET("/v1/moments/docs/openapi.yaml", func(c *gin.Context) {
		// Disable caching
		c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
		c.Header("Pragma", "no-cache")
		c.Header("Expires", "0")
		c.File("./docs/openapi.yaml")
	})

	return engine
}
