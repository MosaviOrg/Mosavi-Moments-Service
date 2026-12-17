package router

import (
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/controller"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type PostsRouterParams struct {
	fx.In
	Group           *gin.RouterGroup `name:"v1-moments"`
	PostsController *controller.PostsController
}

func SetupPostsRoutes(params PostsRouterParams) {
	posts := params.Group.Group("/posts")

	// Create a post
	posts.POST("", params.PostsController.CreatePost)

	// Get the post detail
	posts.GET("/:postId", params.PostsController.GetPostDetail)

	// Delete a post (using the DELETE method)
	posts.DELETE("/:postId", params.PostsController.DeletePost)
}
