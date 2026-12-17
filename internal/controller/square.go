package controller

import (
	"strconv"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/request"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type SquareController struct {
	fx.In

	SquareService *service.SquareService
	Route         *gin.RouterGroup `name:"v1-moments"`
}

func RegisterSquare(c SquareController) {
	c.Route.GET("/square/feed", c.GetSquareFeed)
	c.Route.GET("/square/user", c.GetUserSquarePosts)
	c.Route.GET("/preview", c.GetMomentsPreview)
}

// GetSquareFeed Moments square - pulls the post feed and records the position on entry
func (c *SquareController) GetSquareFeed(ctx *gin.Context) {
	// 1. Get the query parameters
	queryLimits := constant.GetQueryLimits()
	limitStr := ctx.DefaultQuery("limit", strconv.Itoa(queryLimits.DefaultPageLimit))
	cursor := ctx.Query("cursor")
	direction := ctx.Query("direction")
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}
	// Only the format of the User-Agent is checked; its version and language do not change the response
	if err := request.CheckUserAgentFormat(ctx.GetHeader("user-agent")); err != nil {
		response.Error(ctx, xerror.ErrRequestHeaderRequired)
		return
	}

	// 2. Validate and convert parameters
	limit, err := strconv.ParseInt(limitStr, 10, 32)
	if err != nil || limit <= 0 || limit > int64(queryLimits.MaxPageLimit) {
		limit = int64(queryLimits.DefaultPageLimit)
	}

	// direction and cursor must both be present or both be absent
	if (cursor != "" && direction == "") || (cursor == "" && direction != "") {
		response.Error(ctx, xerror.ErrRequestParamsValidateError)
		return
	}

	// 3. Call the service layer to get the square feed
	apiCtx := apicontext.NewApiContext(ctx)
	result, err := c.SquareService.GetSquareFeed(apiCtx, pubkey, int32(limit), cursor, direction)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	// 4. Return the response
	ek := ctx.GetHeader("x-content-ek")
	var isRespEncrypt bool
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		isRespEncrypt = false
	} else {
		isRespEncrypt = true
	}
	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}

// GetUserSquarePosts Moments profile page - returns the posts on the given user's profile page
func (c *SquareController) GetUserSquarePosts(ctx *gin.Context) {
	// 1. Get the query parameters
	queryLimits := constant.GetQueryLimits()
	limitStr := ctx.DefaultQuery("limit", strconv.Itoa(queryLimits.DefaultPageLimit))
	cursor := ctx.Query("cursor")
	direction := ctx.Query("direction")
	targetPubkey := ctx.Query("targetPubkey")
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" || targetPubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}
	// Only the format of the User-Agent is checked; its version and language do not change the response
	if err := request.CheckUserAgentFormat(ctx.GetHeader("user-agent")); err != nil {
		response.Error(ctx, xerror.ErrRequestHeaderRequired)
		return
	}

	// 2. Validate and convert parameters
	limit, err := strconv.ParseInt(limitStr, 10, 32)
	if err != nil || limit <= 0 || limit > int64(queryLimits.MaxPageLimit) {
		limit = int64(queryLimits.DefaultPageLimit)
	}

	// direction and cursor must both be present or both be absent
	if (cursor != "" && direction == "") || (cursor == "" && direction != "") {
		response.Error(ctx, xerror.ErrRequestParamsValidateError)
		return
	}

	// 3. Call the service layer to get the profile page posts
	apiCtx := apicontext.NewApiContext(ctx)
	result, err := c.SquareService.GetUserSquarePosts(apiCtx, pubkey, targetPubkey, int32(limit), cursor, direction)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	// 4. Return the response
	ek := ctx.GetHeader("x-content-ek")
	var isRespEncrypt bool
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		isRespEncrypt = false
	} else {
		isRespEncrypt = true
	}
	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}

// GetMomentsPreview Moments preview - returns the Moments preview information
func (c *SquareController) GetMomentsPreview(ctx *gin.Context) {
	// 1. Get the query parameters
	targetPubkey := ctx.Query("targetPubkey")
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" || targetPubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}
	// Only the format of the User-Agent is checked; its version and language do not change the response
	if err := request.CheckUserAgentFormat(ctx.GetHeader("user-agent")); err != nil {
		response.Error(ctx, xerror.ErrRequestHeaderRequired)
		return
	}

	// 2. Call the service layer to get the preview information
	apiCtx := apicontext.NewApiContext(ctx)
	result, err := c.SquareService.GetMomentsPreview(apiCtx, pubkey, targetPubkey)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	// 3. Return the response
	ek := ctx.GetHeader("x-content-ek")
	var isRespEncrypt bool
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		isRespEncrypt = false
	} else {
		isRespEncrypt = true
	}
	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}
