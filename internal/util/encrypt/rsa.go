package encrypt

import (
	"crypto/md5" //nolint:gosec // MD5 needed for legacy API compatibility
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

func Sign(msg string, config config.Env) string {
	result := ""
	s, err := hex.DecodeString(config.Basic.MosaviServiceNesc)
	if err != nil {
		return result
	}

	sk, _ := btcec.PrivKeyFromBytes(s)
	messageHex := sha256.Sum256([]byte(msg))

	sig, err := schnorr.Sign(sk, messageHex[:])
	if err != nil {
		return result
	}
	return hex.EncodeToString(sig.Serialize())
}

func Verify(message string, sign string, config config.Env) (bool, error) {
	pubkeyHex := config.Basic.MosaviServiceNpub
	// Decode the public key
	pk, err := hex.DecodeString(pubkeyHex)
	if err != nil {
		return false, fmt.Errorf("service public key is invalid hex: %w", err)
	}

	// Parse the public key
	pubkey, err := schnorr.ParsePubKey(pk)
	if err != nil {
		return false, fmt.Errorf("service public key is invalid: %w", err)
	}

	// Decode the signature
	decodeSign, err := hex.DecodeString(sign)
	if err != nil {
		return false, fmt.Errorf("signature is invalid hex: %w", err)
	}
	signature, err := schnorr.ParseSignature(decodeSign)
	if err != nil {
		return false, fmt.Errorf("failed to parse signature: %w", err)
	}

	// Verify the signature
	messageHex := sha256.Sum256([]byte(message))
	return signature.Verify(messageHex[:], pubkey), nil
}

func GenerateSignTarget(inputDict map[string]string, apiKey string) string {
	sortedKeys := make([]string, 0, len(inputDict))
	for key := range inputDict {
		sortedKeys = append(sortedKeys, key)
	}
	sort.Strings(sortedKeys)

	msgList := make([]string, 0, len(sortedKeys))
	for _, key := range sortedKeys {
		msgList = append(msgList, key+"="+inputDict[key])
	}
	msg := strings.Join(msgList, "&")
	hash := md5.Sum([]byte(msg + "&key=" + apiKey)) //nolint:gosec // MD5 needed for legacy API compatibility
	sign := hex.EncodeToString(hash[:])
	return sign
}

func SignForPushMessage(privateKey string, msg string) string {
	result := ""
	s, err := hex.DecodeString(privateKey)
	if err != nil {
		return result
	}

	sk, _ := btcec.PrivKeyFromBytes(s)
	messageHex := sha256.Sum256([]byte(msg))

	sig, err := schnorr.Sign(sk, messageHex[:])
	if err != nil {
		return result
	}
	sign := sig.Serialize()
	return base64.StdEncoding.EncodeToString(sign)
}

// GenerateRandomBytes generates a random byte array
func GenerateRandomBytes(length int) ([]byte, error) {
	bytes := make([]byte, length)
	_, err := rand.Read(bytes)
	if err != nil {
		return nil, err
	}
	return bytes, nil
}
