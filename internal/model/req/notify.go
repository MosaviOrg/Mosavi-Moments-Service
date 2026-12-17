package req

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"
)

// OnlineTriggerRequest is the user online status report request
type OnlineTriggerRequest struct {
	Pubkey string `json:"pubkey" validate:"required,pubkey_format" binding:"required"`
}

// Validate validates the request parameters
func (r *OnlineTriggerRequest) Validate() error {
	validate := validator.New()

	// Register the custom validator
	err := validate.RegisterValidation("pubkey_format", validatePubkeyFormat)
	if err != nil {
		return fmt.Errorf("validation failed: %w", err)
	}

	if err := validate.Struct(r); err != nil {
		return fmt.Errorf("validation failed: %w", err)
	}

	// Additional business rule validation
	if len(r.Pubkey) != 64 {
		return fmt.Errorf("invalid pubkey format: expected 64 hex characters")
	}

	// Convert to lowercase for normalization
	r.Pubkey = strings.ToLower(r.Pubkey)

	return nil
}

// validatePubkeyFormat validates the public key format (64-character hex string)
func validatePubkeyFormat(fl validator.FieldLevel) bool {
	pubkey := fl.Field().String()
	if len(pubkey) != 64 {
		return false
	}
	// Validate that it is a valid hex string
	matched, _ := regexp.MatchString("^[a-fA-F0-9]{64}$", pubkey)
	return matched
}
