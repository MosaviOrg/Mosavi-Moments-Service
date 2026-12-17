package controller

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/encrypt"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type InteractionsControllerParams struct {
	fx.In
	InteractionsService *service.InteractionsService
}

type InteractionsController struct {
	interactionsService *service.InteractionsService
}

func NewInteractionsController(params InteractionsControllerParams) *InteractionsController {
	return &InteractionsController{
		interactionsService: params.InteractionsService,
	}
}

// CreateInteraction creates a post interaction (like / comment / reply to a comment)
func (c *InteractionsController) CreateInteraction(ctx *gin.Context) {
	// 1. Get the path parameters
	postId := ctx.Param("postId")
	replyId := ctx.Param("replyId") // optional parameter, used to reply to a comment

	// 2. Validate parameters
	validationConfig := constant.GetValidationConfig()
	if len(postId) != validationConfig.EventIDLength {
		response.Error(ctx, xerror.ErrInteractionsInvalidPostIdFormat)
		return
	}

	// If there is a replyId, validate its format too
	if replyId != "" && len(replyId) != validationConfig.EventIDLength {
		response.Error(ctx, xerror.ErrInteractionsInvalidEventIdFormat)
		return
	}

	ek := ctx.GetHeader("x-content-ek")
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		var request req.InteractionEventSubmit
		if err := ctx.ShouldBindJSON(&request); err != nil {
			response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
			return
		}

		if err := request.Validate(); err != nil {
			response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
			return
		}

		pubkey := ctx.GetHeader("pubkey")
		if pubkey == "" {
			response.Error(ctx, xerror.ErrInteractionsUnauthorized)
			return
		}

		xerr := verifyEventAuthor(&request.Event, pubkey, xerror.ErrInteractionsInvalidSignatureFormat)
		if xerr != nil {
			response.Error(ctx, xerr)
			return
		}

		var result *res.InteractionCreateData
		var err error
		if replyId != "" {
			// Reply to a comment
			result, err = c.interactionsService.CreateReplyInteraction(ctx, &request.Event, postId, replyId, pubkey)
		} else {
			// Interaction directly on the post (like / comment)
			result, err = c.interactionsService.CreatePostInteraction(ctx, &request.Event, postId, pubkey)
		}

		if err != nil {
			response.Error(ctx, err)
			return
		}

		response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, false)
		return
	}

	// 3. Verify the pubkey permission
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrInteractionsUnauthorized)
		return
	}

	// 4. Read and decrypt the request body
	body, err := io.ReadAll(ctx.Request.Body)
	if err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}

	// Decrypt the request body
	decryptedBody, err := encrypt.HybridDecryptAES(ek, string(body), pubkey, config.EnvConfig)
	if err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}
	log.Debugf("request payload: encrypted_bytes=%d, plain_bytes=%d", len(body), len(decryptedBody))

	// Parse the decrypted JSON
	var request req.InteractionEventSubmit
	if err := json.Unmarshal(decryptedBody, &request); err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}

	// 5. Validate the event content
	if err := request.Validate(); err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}

	// 5.1 Event author check: event.pubkey must be the requester, and the id / signature must be valid (prevents impersonated comments and likes)
	xerr := verifyEventAuthor(&request.Event, pubkey, xerror.ErrInteractionsInvalidSignatureFormat)
	if xerr != nil {
		response.Error(ctx, xerr)
		return
	}

	// 6. Call the service method that matches whether there is a replyId
	var result *res.InteractionCreateData
	if replyId != "" {
		// Reply to a comment
		result, err = c.interactionsService.CreateReplyInteraction(ctx, &request.Event, postId, replyId, pubkey)
	} else {
		// Interaction directly on the post (like / comment)
		result, err = c.interactionsService.CreatePostInteraction(ctx, &request.Event, postId, pubkey)
	}

	// 7. Handle the result
	if err != nil {
		response.Error(ctx, err)
		return
	}

	// 8. Encrypt the response
	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, true)
}

// DeleteInteraction deletes an interaction (removes a like / deletes a comment)
func (c *InteractionsController) DeleteInteraction(ctx *gin.Context) {
	// 1. Get the path parameters
	interactionId := ctx.Param("interactionId")
	if interactionId == "" {
		response.Error(ctx, xerror.ErrInteractionsIdRequired)
		return
	}

	// 2. Validate the interactionId format
	validationConfig := constant.GetValidationConfig()
	if len(interactionId) != validationConfig.EventIDLength {
		response.Error(ctx, xerror.ErrInteractionsInvalidEventIdFormat)
		return
	}

	// 3. Get the requester's pubkey
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrInteractionsUnauthorized)
		return
	}

	pubkey = strings.ToLower(pubkey)

	// 4. Call the service layer to delete
	if err := c.interactionsService.DeleteInteraction(ctx, interactionId, pubkey); err != nil {
		response.Error(ctx, err)
		return
	}

	ek := ctx.GetHeader("x-content-ek")
	var isRespEncrypt bool
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		isRespEncrypt = false
	} else {
		isRespEncrypt = true
	}
	response.EncryptSuccess(ctx, res.EmptyData{}, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}

// GetPostInteractionsPaginated returns the comments and likes of a post page by page (more)
func (c *InteractionsController) GetPostInteractionsPaginated(ctx *gin.Context) {
	// 1. Get the path parameters
	postId := ctx.Param("postId")
	if postId == "" {
		response.Error(ctx, xerror.ErrInteractionsInvalidPostIdFormat)
		return
	}

	// 2. Get the visitor's pubkey
	visitorPubkey := ctx.GetHeader("pubkey")
	if visitorPubkey == "" {
		response.Error(ctx, xerror.ErrInteractionsUnauthorized)
		return
	}
	visitorPubkey = strings.ToLower(visitorPubkey)

	// 3. Validate the postId format
	validationConfig := constant.GetValidationConfig()
	if len(postId) != validationConfig.EventIDLength {
		response.Error(ctx, xerror.ErrInteractionsInvalidPostIdFormat)
		return
	}

	// 4. Get the query parameters
	queryLimits := constant.GetQueryLimits()
	cursor := ctx.Query("cursor")
	direction := ctx.Query("direction")
	interactionType := ctx.DefaultQuery("type", "comment") // defaults to comment when the parameter is not given
	limitStr := ctx.DefaultQuery("limit", strconv.Itoa(queryLimits.DefaultPageLimit))

	// 5. Validate and convert parameters
	limit, err := strconv.ParseInt(limitStr, 10, 32)
	if err != nil || limit <= 0 || limit > int64(queryLimits.MaxPageLimit) {
		limit = int64(queryLimits.DefaultPageLimit)
	}

	// Validate the type parameter
	if interactionType != "" && interactionType != "like" && interactionType != "comment" {
		response.Error(ctx, xerror.ErrRequestParamsValidateError)
		return
	}

	// direction and cursor must both be present or both be absent
	if (cursor != "" && direction == "") || (cursor == "" && direction != "") {
		response.Error(ctx, xerror.ErrRequestParamsValidateError)
		return
	}

	// 6. Call the service layer to get the page (with permission control)
	result, err := c.interactionsService.GetPostInteractionsPaginated(ctx.Request.Context(), postId, visitorPubkey, int32(limit), cursor, direction, interactionType)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	ek := ctx.GetHeader("x-content-ek")
	var isRespEncrypt bool
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		isRespEncrypt = false
	} else {
		isRespEncrypt = true
	}
	response.EncryptSuccess(ctx, result, 0, "success", visitorPubkey, config.EnvConfig, isRespEncrypt)
}
