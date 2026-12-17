package repo

import (
	"errors"
	"fmt"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	gormmods "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type PrivacyRepo struct {
	Client *infra.MomentsClient
}

func NewPrivacyRepo(client *infra.MomentsClient) *PrivacyRepo {
	return &PrivacyRepo{Client: client}
}

func (r *PrivacyRepo) FetchPrivacySettings(ctx *apicontext.ApiContext, pubkey string) (*gormmods.PrivacySetting, error) {
	ctx.Trace()
	var settings gormmods.PrivacySetting
	if err := r.Client.DB.WithContext(ctx.Context).Where("pubkey = ?", pubkey).First(&settings).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Create default settings if not found
			return r.createDefaultPrivacySettings(ctx, pubkey)
		}
		return nil, xerror.Wrap(xerror.ErrPrivacyFetchFailed, fmt.Errorf("fetch privacy settings of %s: %w", logmask.Pubkey(pubkey), err))
	}
	return &settings, nil
}

func (r *PrivacyRepo) FetchBatchPrivacySettings(ctx *apicontext.ApiContext, pubkeyList []string) ([]gormmods.PrivacySetting, error) {
	ctx.Trace()

	if len(pubkeyList) == 0 {
		return []gormmods.PrivacySetting{}, nil
	}

	var settings []gormmods.PrivacySetting
	if err := r.Client.DB.WithContext(ctx.Context).Where("pubkey IN ?", pubkeyList).Find(&settings).Error; err != nil {
		return nil, xerror.Wrap(xerror.ErrPrivacyFetchFailed, fmt.Errorf("fetch privacy settings of %d users: %w", len(pubkeyList), err))
	}

	// Create a map for quick lookup of existing settings
	existingSettings := make(map[string]*gormmods.PrivacySetting)
	for i := range settings {
		existingSettings[settings[i].Pubkey] = &settings[i]
	}

	// Create default settings for missing pubkeys
	var result []gormmods.PrivacySetting
	for _, pubkey := range pubkeyList {
		if setting, exists := existingSettings[pubkey]; exists {
			result = append(result, *setting)
		} else {
			// Create default settings for missing pubkey
			defaultSetting, err := r.createDefaultPrivacySettings(ctx, pubkey)
			if err != nil {
				return nil, err
			}
			result = append(result, *defaultSetting)
		}
	}

	return result, nil
}

// createDefaultPrivacySettings creates default privacy settings for a new user
func (r *PrivacyRepo) createDefaultPrivacySettings(ctx *apicontext.ApiContext, pubkey string) (*gormmods.PrivacySetting, error) {
	ctx.Trace()

	// Insert if it does not exist
	defaultSettings := &gormmods.PrivacySetting{
		Pubkey:                  pubkey,
		DefaultFriendsViewScope: 0,     // no limit
		StrangersCanViewLastTen: false, // strangers cannot view
		MomentsBackgroundUrl:    "",    // no background image
		ShowLocation:            false, // do not show the location
		Location:                "",    // no location information
		CustomSign:              "",    // no personal signature
		CreatedAt:               time.Now(),
		UpdatedAt:               time.Now(),
	}

	err := r.Client.DB.WithContext(ctx.Context).
		Clauses(clause.OnConflict{DoNothing: true}).
		Create(defaultSettings).Error
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrPrivacyCreateDefaultFailed, fmt.Errorf("insert default privacy settings of %s: %w", logmask.Pubkey(pubkey), err))
	}

	// Whether or not the insert succeeded, query and return the current latest settings
	var setting gormmods.PrivacySetting
	err = r.Client.DB.WithContext(ctx.Context).
		Where("pubkey = ?", pubkey).
		First(&setting).Error
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrPrivacyCreateDefaultFailed, fmt.Errorf("read default privacy settings of %s: %w", logmask.Pubkey(pubkey), err))
	}

	return defaultSettings, nil
}

func (r *PrivacyRepo) UpdatePrivacySettings(ctx *apicontext.ApiContext, pubkey string, form req.UpdatePrivacySettingsRequest) (*gormmods.PrivacySetting, error) {
	ctx.Trace()

	// Fetch existing settings to ensure updates are applied correctly
	existingSettings, err := r.FetchPrivacySettings(ctx, pubkey)
	if err != nil {
		return nil, xerror.Wrap(xerror.ErrPrivacyFetchFailed, err)
	}

	// Apply updates from the request - only update fields that are provided (non-nil pointers)
	if form.DefaultFriendsViewScopeDays != nil {
		existingSettings.DefaultFriendsViewScope = *form.DefaultFriendsViewScopeDays
	}
	if form.StrangersCanViewLastTen != nil {
		existingSettings.StrangersCanViewLastTen = *form.StrangersCanViewLastTen
	}
	if form.MomentsBackgroundUrl != nil {
		existingSettings.MomentsBackgroundUrl = *form.MomentsBackgroundUrl
	}

	// Save the updated settings back to the database
	if err := r.Client.DB.WithContext(ctx.Context).Save(existingSettings).Error; err != nil {
		return nil, xerror.Wrap(xerror.ErrPrivacyUpdateFailed, fmt.Errorf("save privacy settings of %s: %w", logmask.Pubkey(pubkey), err))
	}

	return existingSettings, nil
}
