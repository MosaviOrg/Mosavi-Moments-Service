package gorm

import (
	"time"

	"gorm.io/gorm"
)

type Relation struct {
	ID           int64  `gorm:"column:id;primaryKey;autoIncrement"`
	Pubkey       string `gorm:"column:pubkey;type:char(64);not null;index:idx_relations_pubkey"`
	TargetPubkey string `gorm:"column:target_pubkey;type:char(64);not null;index:idx_relations_target_pubkey"`

	// Basic relation (from the external contacts system)
	IsFriend bool `gorm:"column:is_friend;default:false;not null"`
	IsBlock  bool `gorm:"column:is_block;default:false;not null"`

	// Moments-specific permission settings
	ForbiddenView bool `gorm:"column:forbidden_view;default:false;not null"` // do not let them view
	MuteMoments   bool `gorm:"column:mute_moments;default:false;not null"`   // do not view their moments
	OnlyChat      bool `gorm:"column:only_chat;default:false;not null"`      // chat only

	// Auxiliary information
	RemarkName  string `gorm:"column:remark_name;size:255;default:''"`
	SyncVersion int64  `gorm:"column:sync_version;default:0;not null"`

	// Time management
	CreatedAt time.Time      `gorm:"column:created_at;autoCreateTime;not null"`
	UpdatedAt time.Time      `gorm:"column:updated_at;autoUpdateTime;not null"`
	DeletedAt gorm.DeletedAt `gorm:"column:deleted_at;index:idx_relations_deleted"`
}

func (Relation) TableName() string {
	return "relations"
}
