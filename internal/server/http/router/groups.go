package router

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type RouteGroups struct {
	fx.Out

	V1Moments *gin.RouterGroup `name:"v1-moments"`
}

func CreateGroups(engine *gin.Engine) RouteGroups {
	return RouteGroups{
		V1Moments: engine.Group("/v1/moments"),
	}
}
