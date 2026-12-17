package controller

import (
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type Health struct {
	fx.In

	HealthService *service.Health
	Route         *gin.RouterGroup `name:"v1-moments"`
}

func RegisterHealth(c Health) {
	c.Route.GET("/health", c.Health)
}

func (c *Health) Health(ctx *gin.Context) {
	apiCtx := apicontext.NewApiContext(ctx)
	if r, err := c.HealthService.HealthCheck(apiCtx); err != nil {
		response.Error(ctx, err)
	} else {
		response.Success(ctx, r, 0, "success")
	}
}
