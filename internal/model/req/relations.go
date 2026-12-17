package req

type UpsertRelationRequest struct {
	Pubkey         string `binding:"required"                         json:"pubkey"`
	RelationPubkey string `binding:"required"                         json:"relation_pubkey"`
	RelationType   string `binding:"required,oneof=follow mute block" json:"relation_type"`
}

type RelationItem struct {
	Pubkey    string `json:"pubkey" binding:"required,len=64"`
	UpdatedAt int64  `json:"updatedAt" binding:"required"`
}

type ReportRelationsRequest struct {
	Method          string         `json:"method" binding:"required,oneof=upsert delete"`
	FriendRelations []RelationItem `json:"friendRelations" binding:"dive"`
	BlockRelations  []RelationItem `json:"blockRelations" binding:"dive"` // kept for backward compatibility
}

// PrivacyListRequest is the response structure for the various privacy lists
type PrivacyListRequest struct {
	Pubkeys []string `json:"pubkeys" binding:"required,dive,len=64"`
}

// PrivacyListResponse is the response for getting the various privacy lists
type PrivacyListResponse struct {
	Code int                    `json:"code"`
	Msg  string                 `json:"msg"`
	Data PrivacyListDataWrapper `json:"data"`
}

type PrivacyListDataWrapper struct {
	Offset int              `json:"offset"`
	Limit  int              `json:"limit"`
	Total  int64            `json:"total"`
	List   []FriendLiteItem `json:"list"` // the field name varies with the list type
}

type FriendLiteItem struct {
	FriendId int64  `json:"friendId,omitempty"`
	Pubkey   string `json:"pubkey"`
}
