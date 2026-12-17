package controller

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/encrypt"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/request"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type PostsControllerParams struct {
	fx.In
	PostsService *service.PostsService
}

type PostsController struct {
	postsService *service.PostsService
}

func NewPostsController(params PostsControllerParams) *PostsController {
	return &PostsController{
		postsService: params.PostsService,
	}
}

// CreatePost publishes a post
func (c *PostsController) CreatePost(ctx *gin.Context) {
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrInteractionsUnauthorized)
		return
	}
	// Only the format of the User-Agent is checked; its version and language do not change the response
	if err := request.CheckUserAgentFormat(ctx.GetHeader("user-agent")); err != nil {
		response.Error(ctx, xerror.ErrRequestHeaderRequired)
		return
	}

	// Decrypt the request body
	ek := ctx.GetHeader("x-content-ek")
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		var request req.PostEventSubmit
		if err := ctx.ShouldBindJSON(&request); err != nil {
			response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
			return
		}

		if err := request.Validate(); err != nil {
			response.Error(ctx, xerror.Wrap(c.mapValidationError(err), err))
			return
		}

		xerr := verifyEventAuthor(&request.Event, pubkey, xerror.ErrPostsInvalidSignatureFormat)
		if xerr != nil {
			response.Error(ctx, xerr)
			return
		}

		result, err := c.postsService.CreatePost(ctx.Request.Context(), &request)
		if err != nil {
			response.Error(ctx, err)
			return
		}

		response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, false)
		return
	}

	// Read and decrypt the request body
	body, err := io.ReadAll(ctx.Request.Body)
	if err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}

	decryptedBody, err := encrypt.HybridDecryptAES(ek, string(body), pubkey, config.EnvConfig)
	if err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}
	log.Debugf("request payload: encrypted_bytes=%d, plain_bytes=%d", len(body), len(decryptedBody))

	// Parse the decrypted JSON
	var request req.PostEventSubmit
	if err := json.Unmarshal(decryptedBody, &request); err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrPrivacyInvalidRequestFormat, err))
		return
	}

	if err := request.Validate(); err != nil {
		response.Error(ctx, xerror.Wrap(c.mapValidationError(err), err))
		return
	}

	xerr := verifyEventAuthor(&request.Event, pubkey, xerror.ErrPostsInvalidSignatureFormat)
	if xerr != nil {
		response.Error(ctx, xerr)
		return
	}

	result, err := c.postsService.CreatePost(ctx.Request.Context(), &request)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, true)
}

// GetPostDetail returns the post detail
func (c *PostsController) GetPostDetail(ctx *gin.Context) {
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrInteractionsUnauthorized)
		return
	}
	// Only the format of the User-Agent is checked; its version and language do not change the response
	if err := request.CheckUserAgentFormat(ctx.GetHeader("user-agent")); err != nil {
		response.Error(ctx, xerror.ErrRequestHeaderRequired)
		return
	}

	postID := ctx.Param("postId")
	if postID == "" {
		response.Error(ctx, xerror.ErrPostsIdRequired)
		return
	}

	// Get the visitor's pubkey (optional, because post details may allow anonymous access)
	visitorPubkey := ctx.GetHeader("pubkey")
	if visitorPubkey != "" {
		visitorPubkey = strings.ToLower(visitorPubkey)
	}

	result, err := c.postsService.GetPostDetail(ctx.Request.Context(), postID, visitorPubkey)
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
	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}

// DeletePost deletes a post
func (c *PostsController) DeletePost(ctx *gin.Context) {
	postID := ctx.Param("postId")
	if postID == "" {
		response.Error(ctx, xerror.ErrPostsIdRequired)
		return
	}

	// Get the requester's pubkey
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrRequestHeaderRequired)
		return
	}

	// Validate the postID format
	if len(postID) != 64 {
		response.Error(ctx, xerror.ErrPostsInvalidEventIdFormat)
		return
	}

	// Validate the pubkey format
	if len(pubkey) != 64 {
		response.Error(ctx, xerror.ErrPostsInvalidPubkeyFormat)
		return
	}

	// Call the service layer to delete the post (new simplified logic)
	err := c.postsService.DeletePostByID(ctx.Request.Context(), postID, pubkey)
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
	response.EncryptSuccess(ctx, res.EmptyData{}, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}

// mapValidationError maps validation errors to standard errors
func (c *PostsController) mapValidationError(err error) *xerror.Error {
	if errors.Is(err, req.ErrVisibilityNotSupported) {
		return xerror.ErrPostsVisibilityNotSupported
	}

	errMsg := err.Error()

	// Match error types by priority
	errorMappings := map[string]*xerror.Error{
		"invalid event kind":                          xerror.ErrPostsInvalidEventKind,
		"invalid pubkey format":                       xerror.ErrPostsInvalidPubkeyFormat,
		"invalid event id format":                     xerror.ErrPostsInvalidEventIdFormat,
		"invalid signature format":                    xerror.ErrPostsInvalidSignatureFormat,
		"invalid content format":                      xerror.ErrPostsInvalidContentFormat,
		"invalid post id format":                      xerror.ErrPostsInvalidEventIdFormat,
		"missing required fields":                     xerror.ErrPostsMissingRequiredFields,
		"timestamp too far":                           xerror.ErrPostsInvalidTimestamp,
		"timestamp too old":                           xerror.ErrPostsInvalidTimestamp,
		"delete event is invalid":                     xerror.ErrPostsInvalidRequestFormat,
		"content or mediaList must have at least one": xerror.ErrPostsContentOrMediaRequired,
		"incomplete articleInfo":                      xerror.ErrPostsIncompleteArticleInfo,
		"content cannot be empty":                     xerror.ErrPostsContentOrMediaRequired,
		"content too long":                            xerror.ErrPostsContentTooLong,
		"too many media items":                        xerror.ErrPostsTooManyMediaItems,
		"invalid media item":                          xerror.ErrPostsUnsupportedMediaType,
		"unsupported media type":                      xerror.ErrPostsUnsupportedMediaType,
	}

	for key, xerr := range errorMappings {
		if strings.Contains(errMsg, key) {
			return xerr
		}
	}

	return xerror.ErrRequestParamsValidateError
}
