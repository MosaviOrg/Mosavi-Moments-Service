package gorm

import "time"

type PrivacySetting struct {
	ID                      int64     `gorm:"primaryKey;autoIncrement;column:id"`
	Pubkey                  string    `gorm:"uniqueIndex;column:pubkey;size:128;not null"`
	DefaultFriendsViewScope int       `gorm:"column:default_friends_view_scope;default:0;check:default_friends_view_scope IN (0,3,30,180)"`
	StrangersCanViewLastTen bool      `gorm:"column:strangers_can_view_last_ten;default:false;not null"`
	MomentsBackgroundUrl    string    `gorm:"column:moments_background_url;size:2048;default:''"`
	ShowLocation            bool      `gorm:"column:show_location;default:false;not null"`
	Location                string    `gorm:"column:location;size:500;default:''"`
	CustomSign              string    `gorm:"column:custom_sign;size:1000;default:''"`
	CreatedAt               time.Time `gorm:"column:created_at;autoCreateTime;not null"`
	UpdatedAt               time.Time `gorm:"column:updated_at;autoUpdateTime;not null"`
}

func (PrivacySetting) TableName() string {
	return "privacy_settings"
}
