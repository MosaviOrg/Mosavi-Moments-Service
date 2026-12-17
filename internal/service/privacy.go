package service

import (
	"fmt"

	gormmods "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
)

type PrivacyService struct {
	PrivacyRepo *repo.PrivacyRepo
}

func NewPrivacyService(privacyRepo *repo.PrivacyRepo) *PrivacyService {
	return &PrivacyService{
		PrivacyRepo: privacyRepo,
	}
}

func (s *PrivacyService) GetPrivacySettings(ctx *apicontext.ApiContext, pubkey string) (*gormmods.PrivacySetting, error) {
	ctx.Trace()
	settings, err := s.PrivacyRepo.FetchPrivacySettings(ctx, pubkey)
	if err != nil {
		// Logged once with the cause by response.Error
		return nil, xerror.Wrap(xerror.ErrPrivacyFetchFailed, fmt.Errorf("get privacy settings of %s: %w", logmask.Pubkey(pubkey), err))
	}
	return settings, nil
}

func (s *PrivacyService) UpdatePrivacySettings(ctx *apicontext.ApiContext, pubkey string, form req.UpdatePrivacySettingsRequest) (*gormmods.PrivacySetting, error) {
	ctx.Trace()
	updatedSettings, err := s.PrivacyRepo.UpdatePrivacySettings(ctx, pubkey, form)
	if err != nil {
		// Logged once with the cause by response.Error
		return nil, xerror.Wrap(xerror.ErrPrivacyUpdateFailed, fmt.Errorf("update privacy settings of %s: %w", logmask.Pubkey(pubkey), err))
	}
	return updatedSettings, nil
}
