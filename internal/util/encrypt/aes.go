package encrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

// pkcs7Padding pads
func pkcs7Padding(data []byte, blockSize int) []byte {
	// Work out how many bytes are missing: at least 1, at most blockSize
	padding := blockSize - len(data)%blockSize
	// Fill up: copy the slice []byte{byte(padding)} padding times
	padText := bytes.Repeat([]byte{byte(padding)}, padding)
	return append(data, padText...)
}

// pkcs7UnPadding is the reverse of the padding
func pkcs7UnPadding(data []byte) ([]byte, error) {
	length := len(data)
	if length == 0 {
		return nil, errors.New("invalid encrypted string")
	}
	// Get the number of padding bytes
	unPadding := int(data[length-1])
	return data[:(length - unPadding)], nil
}

// AesEncrypt encrypts
func AesEncrypt(data []byte, key []byte) ([]byte, error) {
	// Create the cipher instance
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// Get the block size
	blockSize := block.BlockSize()
	// Pad
	encryptBytes := pkcs7Padding(data, blockSize)
	// Initialize the slice that receives the encrypted data
	crypted := make([]byte, len(encryptBytes))
	// Use the CBC mode
	blockMode := cipher.NewCBCEncrypter(block, key[:blockSize])
	// Perform the encryption
	blockMode.CryptBlocks(crypted, encryptBytes)
	return crypted, nil
}

// AesDecrypt decrypts
func AesDecrypt(data []byte, key []byte) ([]byte, error) {
	// Create the instance
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// Get the block size
	blockSize := block.BlockSize()
	// Use CBC
	blockMode := cipher.NewCBCDecrypter(block, key[:blockSize])
	// Initialize the slice that receives the decrypted data
	crypted := make([]byte, len(data))
	// Perform the decryption
	blockMode.CryptBlocks(crypted, data)
	// Remove the padding
	crypted, err = pkcs7UnPadding(crypted)
	if err != nil {
		return nil, err
	}
	return crypted, nil
}

// AesEncryptWithIV encrypts, supporting a non-fixed IV
func AesEncryptWithIV(data []byte, key []byte, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	blockSize := block.BlockSize()
	if len(iv) != blockSize {
		return nil, errors.New("invalid IV length")
	}
	encryptBytes := pkcs7Padding(data, blockSize)
	crypted := make([]byte, len(encryptBytes))
	blockMode := cipher.NewCBCEncrypter(block, iv)
	blockMode.CryptBlocks(crypted, encryptBytes)
	return crypted, nil
}

// AesDecryptWithIV decrypts, supporting a non-fixed IV
func AesDecryptWithIV(data []byte, key []byte, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	blockSize := block.BlockSize()
	if len(iv) != blockSize {
		return nil, errors.New("invalid IV length")
	}
	decrypted := make([]byte, len(data))
	blockMode := cipher.NewCBCDecrypter(block, iv)
	blockMode.CryptBlocks(decrypted, data)
	return pkcs7UnPadding(decrypted)
}

func PadBase64String(encoded string, length int) (string, error) {
	// Remove the existing padding characters
	encoded = strings.TrimRight(encoded, "=")

	// Calculate the length that needs to be padded
	padding := length - len(encoded)
	if padding < 0 {
		return "", errors.New("target length is less than the original encoded string length")
	}

	// Pad with equals signs
	paddedEncoded := encoded + strings.Repeat("=", padding)
	return paddedEncoded, nil
}

func EncryptionByAes(data []byte, encryptionKey string, ivBase64 string) (string, error) {
	key, err := base64.StdEncoding.DecodeString(encryptionKey)
	if err != nil {
		return "", err
	}
	blockSize := aes.BlockSize
	var iv []byte
	if ivBase64 != "" {
		iv, err = base64.StdEncoding.DecodeString(ivBase64)
		if err != nil {
			return "", err
		}
	} else {
		iv = key[:blockSize]
	}
	encrypted, err := AesEncryptWithIV(data, key, iv)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(encrypted), nil
}

func DecryptionByAes(data string, encryptionKey string, ivBase64 string) ([]byte, error) {
	encryptedData, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, err
	}
	key, err := base64.StdEncoding.DecodeString(encryptionKey)
	if err != nil {
		return nil, err
	}
	blockSize := aes.BlockSize
	var iv []byte
	if ivBase64 != "" {
		iv, err = base64.StdEncoding.DecodeString(ivBase64)
		if err != nil {
			return nil, err
		}
	} else {
		iv = key[:blockSize]
	}
	return AesDecryptWithIV(encryptedData, key, iv)
}

// DeriveKey derives a key from secret, info, and path using SHA-256
func DeriveKey(secret, info, path string) ([]byte, error) {
	input := fmt.Sprintf("%s:%s:%s", secret, info, path)

	// Use SHA-256 to derive the key
	hash := sha256.Sum256([]byte(input))

	// Take the first 32 bytes (256 bits) of the hash
	key := hash[:]

	return key, nil
}

// AESEncryptExt encrypts text using the derived key and returns the base64 encoded ciphertext and IV
func AESEncryptExt(key []byte, text string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}

	// Generate a new IV
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return "", err
	}

	// Pad the text
	padding := aes.BlockSize - len(text)%aes.BlockSize
	padtext := append([]byte(text), bytes.Repeat([]byte{byte(padding)}, padding)...)

	ciphertext := make([]byte, len(padtext))
	mode := cipher.NewCBCEncrypter(block, iv)
	mode.CryptBlocks(ciphertext, padtext)

	// Return the base64 encoded ciphertext and IV
	return fmt.Sprintf("%s?iv=%s", base64.StdEncoding.EncodeToString(ciphertext), base64.StdEncoding.EncodeToString(iv)), nil
}

// AESDecryptExt decrypts the base64 encoded ciphertext and IV using the derived key
func AESDecryptExt(key []byte, data string) (string, error) {
	parts := strings.Split(data, "?iv=")
	if len(parts) != 2 {
		return "", errors.New("invalid data format")
	}

	ciphertext, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		return "", err
	}

	iv, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", err
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}

	if len(ciphertext) < aes.BlockSize {
		return "", errors.New("ciphertext too short")
	}

	if len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("ciphertext is not a multiple of the block size")
	}

	mode := cipher.NewCBCDecrypter(block, iv)
	mode.CryptBlocks(ciphertext, ciphertext)

	// Remove padding
	padding := int(ciphertext[len(ciphertext)-1])
	if padding > aes.BlockSize || padding == 0 {
		return "", errors.New("invalid padding")
	}
	plaintext := ciphertext[:len(ciphertext)-padding]

	return string(plaintext), nil
}

func AesEncryptWithDk(data []byte, encryptKey string, encryptInfo string, path string) (string, error) {
	// Encrypt the response data
	key, err := DeriveKey(encryptKey, encryptInfo, path)
	if err != nil {
		return "", err
	}
	encryptData, err := AESEncryptExt(key, string(data))
	if err != nil {
		return "", err
	}

	return encryptData, nil
}

func AesDecryptWithDk(data string, encryptKey string, encryptInfo string, path string) (string, error) {
	// Encrypt the response data
	key, err := DeriveKey(encryptKey, encryptInfo, path)
	if err != nil {
		return "", err
	}
	decryptData, err := AESDecryptExt(key, data)
	if err != nil {
		return "", err
	}

	return decryptData, nil
}
