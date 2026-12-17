package controller

import (
	"encoding/json"
	"io"
	"net/url"
	"slices"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/service"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/encrypt"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/response"
	"github.com/gin-gonic/gin"
	"go.uber.org/fx"
)

type PrivacyController struct {
	fx.In

	PrivacyService   *service.PrivacyService
	RelationsService *service.RelationsService
	Route            *gin.RouterGroup `name:"v1-moments"`
}

func RegisterPrivacy(c PrivacyController) {
	c.Route.GET("/privacy/settings", c.GetPrivacySettings)
	c.Route.POST("/privacy/settings", c.UpdatePrivacySettings)
	c.Route.POST("/privacy/relations", c.ReportRelations)
}

func (c *PrivacyController) GetPrivacySettings(ctx *gin.Context) {
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}

	apiCtx := apicontext.NewApiContext(ctx)
	targetPubkey := ctx.Query("targetPubkey")
	if targetPubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}

	settings, err := c.PrivacyService.GetPrivacySettings(apiCtx, targetPubkey)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	// Convert object to key-value structure for frontend
	kvSettings := map[string]interface{}{
		"defaultFriendsViewScopeDays": settings.DefaultFriendsViewScope,
		"strangersCanViewLastTen":     settings.StrangersCanViewLastTen,
		"momentsBackgroundUrl":        settings.MomentsBackgroundUrl,
	}

	ek := ctx.GetHeader("x-content-ek")
	var isRespEncrypt bool
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		isRespEncrypt = false
	} else {
		isRespEncrypt = true
	}
	response.EncryptSuccess(ctx, kvSettings, 0, "success", pubkey, config.EnvConfig, isRespEncrypt)
}

func (c *PrivacyController) UpdatePrivacySettings(ctx *gin.Context) {
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}

	ek := ctx.GetHeader("x-content-ek")
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		var request req.UpdatePrivacySettingsRequest
		if err := ctx.ShouldBindJSON(&request); err != nil {
			response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
			return
		}

		if err := c.validatePrivacySettingsRequest(request); err != nil {
			response.Error(ctx, err)
			return
		}

		apiCtx := apicontext.NewApiContext(ctx)
		settings, err := c.PrivacyService.UpdatePrivacySettings(apiCtx, pubkey, request)
		if err != nil {
			response.Error(ctx, err)
			return
		}

		// Return response matching OpenAPI specification
		result := map[string]interface{}{
			"defaultFriendsViewScopeDays": settings.DefaultFriendsViewScope,
			"strangersCanViewLastTen":     settings.StrangersCanViewLastTen,
			"momentsBackgroundUrl":        settings.MomentsBackgroundUrl,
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

	// Decrypt the request body

	decryptedBody, err := encrypt.HybridDecryptAES(ek, string(body), pubkey, config.EnvConfig)
	if err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
		return
	}
	log.Debugf("request payload: encrypted_bytes=%d, plain_bytes=%d", len(body), len(decryptedBody))

	// Parse the decrypted JSON
	var updateReq req.UpdatePrivacySettingsRequest
	if err = json.Unmarshal(decryptedBody, &updateReq); err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrPrivacyInvalidRequestFormat, err))
		return
	}

	// Validate input settings
	if err = c.validatePrivacySettingsRequest(updateReq); err != nil {
		response.Error(ctx, err)
		return
	}

	apiCtx := apicontext.NewApiContext(ctx)
	settings, err := c.PrivacyService.UpdatePrivacySettings(apiCtx, pubkey, updateReq)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	// Return response matching OpenAPI specification
	result := map[string]interface{}{
		"defaultFriendsViewScopeDays": settings.DefaultFriendsViewScope,
		"strangersCanViewLastTen":     settings.StrangersCanViewLastTen,
		"momentsBackgroundUrl":        settings.MomentsBackgroundUrl,
	}
	response.EncryptSuccess(ctx, result, 0, "success", pubkey, config.EnvConfig, true)
}

// validatePrivacySettingsRequest validates the new request structure
func (c *PrivacyController) validatePrivacySettingsRequest(req req.UpdatePrivacySettingsRequest) error {
	validationConfig := constant.GetValidationConfig()
	validScopeDays := validationConfig.ValidScopeDaysList

	// Validate defaultFriendsViewScopeDays if provided
	if req.DefaultFriendsViewScopeDays != nil {
		if !slices.Contains(validScopeDays, *req.DefaultFriendsViewScopeDays) {
			return xerror.ErrPrivacyInvalidScopeValue
		}
	}

	// Validate momentsBackgroundUrl if provided
	if req.MomentsBackgroundUrl != nil && *req.MomentsBackgroundUrl != "" {
		if _, err := url.ParseRequestURI(*req.MomentsBackgroundUrl); err != nil {
			return xerror.ErrPrivacyInvalidUrlFormat
		}
	}

	// strangersCanViewLastTen validation is handled by Go's type system (bool pointer)
	return nil
}

func (c *PrivacyController) ReportRelations(ctx *gin.Context) {
	pubkey := ctx.GetHeader("pubkey")
	if pubkey == "" {
		response.Error(ctx, xerror.ErrPrivacyMissingPubkey)
		return
	}

	ek := ctx.GetHeader("x-content-ek")
	if ek == "" && config.EnvConfig.Basic.IsDebug() {
		var request req.ReportRelationsRequest
		if err := ctx.ShouldBindJSON(&request); err != nil {
			response.Error(ctx, xerror.Wrap(xerror.ErrInteractionsInvalidRequestFormat, err))
			return
		}

		apiCtx := apicontext.NewApiContext(ctx)
		err := c.RelationsService.ReportRelations(apiCtx, pubkey, request)
		if err != nil {
			response.Error(ctx, err)
			return
		}

		response.EncryptSuccess(ctx, map[string]interface{}{}, 0, "success", pubkey, config.EnvConfig, false)
		return
	}

	// Read and decrypt the request body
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
	var reportReq req.ReportRelationsRequest
	if err = json.Unmarshal(decryptedBody, &reportReq); err != nil {
		response.Error(ctx, xerror.Wrap(xerror.ErrPrivacyInvalidRequestFormat, err))
		return
	}

	apiCtx := apicontext.NewApiContext(ctx)
	err = c.RelationsService.ReportRelations(apiCtx, pubkey, reportReq)
	if err != nil {
		response.Error(ctx, err)
		return
	}

	response.EncryptSuccess(ctx, map[string]interface{}{}, 0, "success", pubkey, config.EnvConfig, true)
}
