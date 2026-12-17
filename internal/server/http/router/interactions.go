package router

import (
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/controller"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type InteractionsRouterParams struct {
	fx.In
	Group                  *gin.RouterGroup `name:"v1-moments"`
	InteractionsController *controller.InteractionsController
}

func SetupInteractionsRoutes(params InteractionsRouterParams) {
	interactions := params.Group.Group("/posts/interactions")

	// Get the comments and likes of a post page by page (more)
	interactions.GET("/:postId", params.InteractionsController.GetPostInteractionsPaginated)

	// Create a post interaction (like / comment / reply to a comment) - replyId is an optional parameter
	interactions.POST("/:postId", params.InteractionsController.CreateInteraction)
	interactions.POST("/:postId/:replyId", params.InteractionsController.CreateInteraction)

	// Delete an interaction (remove a like / delete a comment)
	interactions.DELETE("/:interactionId", params.InteractionsController.DeleteInteraction)
}
