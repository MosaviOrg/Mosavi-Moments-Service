package req

// UpdatePrivacySettingsRequest matches the OpenAPI specification
type UpdatePrivacySettingsRequest struct {
	MomentsBackgroundUrl        *string `json:"momentsBackgroundUrl,omitempty"`
	DefaultFriendsViewScopeDays *int    `json:"defaultFriendsViewScopeDays,omitempty"`
	StrangersCanViewLastTen     *bool   `json:"strangersCanViewLastTen,omitempty"`

	ShowLocation *bool   `json:"showLocation,omitempty"`
	Location     *string `json:"location,omitempty"`
	CustomSign   *string `json:"customSign,omitempty"`
}
