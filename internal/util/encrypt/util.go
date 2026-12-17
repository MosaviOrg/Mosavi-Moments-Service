package encrypt

import (
	"crypto/md5" //nolint:gosec // MD5 needed for legacy API compatibility
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2/schnorr" // import the schnorr-signature-related package
)

// VerifyStringMap is the function that verifies a message signature
func VerifyStringMap(signParams map[string]string, pubkey string, sign string) (bool, error) {
	sortedSignParamsStr := StringMap2SortedString(signParams)
	messageHex := GenMD5WithString(sortedSignParamsStr)
	// When an exception occurs or the verification fails
	return VerifySignature(pubkey, sign, messageHex)
}

// VerifyObject is the function that verifies a message signature
func VerifyObject[T any](signParams T, pubkey string, sign string) (bool, error) {
	sortedSignParamsStr := Object2SortedString(signParams)
	messageHex := GenMD5WithString(sortedSignParamsStr)
	// When an exception occurs or the verification fails
	return VerifySignature(pubkey, sign, messageHex)
}

func VerifyString(sortedSignParamsStr string, pubkey string, sign string) (bool, error) {
	// When an exception occurs or the verification fails
	return VerifySignature(pubkey, sign, GenMD5WithString(sortedSignParamsStr))
}

func GenMD5WithString(params string) string {
	hash := md5.Sum([]byte(params)) //nolint:gosec // MD5 needed for legacy API compatibility
	return hex.EncodeToString(hash[:])
}

// GenMD5WithStringMap generates the MD5
func GenMD5WithStringMap(params map[string]string, token string) string {
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys) // sort the keys

	paramsList := make([]string, 0, len(keys))
	for _, key := range keys {
		paramsList = append(paramsList, fmt.Sprintf("%s=%s", key, params[key]))
	}
	paramsStr := strings.Join(paramsList, "&")
	signStr := paramsStr + "&key=" + token
	hash := md5.Sum([]byte(signStr)) //nolint:gosec // MD5 needed for legacy API compatibility
	return hex.EncodeToString(hash[:])
}

// VerifySignature is the function that verifies a message signature
func VerifySignature(pubKey string, sign string, messageHex string) (bool, error) {
	valid, err := VerifyMessageSignature(pubKey, messageHex, sign)
	if err != nil {
		// An exception occurred during signature verification
		return false, err
	}
	return valid, nil
}

// VerifyMessageSignature verifies the correctness of a signature from the public key, the signature and extra information
func VerifyMessageSignature(pubkeyHex string, message string, headerSign string) (bool, error) {
	// Decode the public key
	pk, err := hex.DecodeString(pubkeyHex)
	if err != nil {
		return false, fmt.Errorf("event pubkey '%s' is invalid hex: %w", pubkeyHex, err)
	}

	// Parse the public key
	pubkey, err := schnorr.ParsePubKey(pk)
	if err != nil {
		return false, fmt.Errorf("event has invalid pubkey '%s': %w", pubkeyHex, err)
	}

	// Decode the signature
	decodeSign, err := hex.DecodeString(headerSign)
	if err != nil {
		return false, fmt.Errorf("decodeSign '%s' is invalid hex: %w", headerSign, err)
	}
	signature, err := schnorr.ParseSignature(decodeSign)
	if err != nil {
		return false, fmt.Errorf("failed to parse signature: %w", err)
	}

	// Verify the signature
	messageHex := sha256.Sum256([]byte(message))
	return signature.Verify(messageHex[:], pubkey), nil
}
