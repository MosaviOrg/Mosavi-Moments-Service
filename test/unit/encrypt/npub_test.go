package encrypt

import (
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	encrypt2 "github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/encrypt"
)

func TestHybridEncryptDecryptAES(t *testing.T) {
	// Test configuration with a test server private key
	cfg := config.Env{
		Basic: config.Basic{
			MosaviServiceNpub: "81a463ffc5fc49e9821f9f1a2df2e8566540b338f2b3bd29d8f59e0422090a3a",
			MosaviServiceNesc: "eba0f3ed6267186bec0f49dac6898dc44098dcd3a09d3b3bb40eaadabd7247cf",
		},
	}

	// Client public key provided
	clientPubkeyHex := "0569bfc7a103ede7a44b78d4c97f7d6d4cb1a809c42b9929468bbed1fac71282"

	tests := []struct {
		name    string
		content []byte
	}{
		{
			name:    "simple text",
			content: []byte("Hello, World!"),
		},
		{
			name:    "empty content",
			content: []byte(""),
		},
		{
			name:    "unicode content",
			content: []byte("你好世界 🌍"),
		},
		{
			name:    "long content",
			content: []byte("This is a very long message that should test the encryption and decryption with AES-CBC mode to ensure the hybrid encryption works correctly."),
		},
		{
			name:    "binary data",
			content: []byte{0x00, 0x01, 0x02, 0x03, 0xFF, 0xFE, 0xFD, 0xFC},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Test encryption
			wire, err := encrypt2.HybridEncryptAES(tt.content, clientPubkeyHex, cfg)
			if err != nil {
				t.Fatalf("HybridEncryptAES failed: %v", err)
			}

			// Verify wire structure
			if wire.Header.EK == "" {
				t.Error("Expected non-empty encrypted key")
			}
			if wire.Body.CT == "" {
				t.Error("Expected non-empty ciphertext")
			}
			if wire.Body.IV != "" {
				t.Error("Expected IV to be empty string")
			}
			// Verify CT is base64 encoded (no special format expected with EncryptionByAes)
			if !isValidBase64(wire.Body.CT) {
				t.Error("Expected CT to be valid base64")
			}

			// Test decryption
			decrypted, err := encrypt2.HybridDecryptAES(wire.Header.EK, wire.Body.CT, clientPubkeyHex, cfg)
			if err != nil {
				t.Fatalf("HybridDecryptAES failed: %v", err)
			}

			// Verify decrypted content matches original
			if string(decrypted) != string(tt.content) {
				t.Errorf("Decrypted content doesn't match original.\nExpected: %q\nGot: %q", string(tt.content), string(decrypted))
			}
		})
	}
}

func TestHybridEncryptDecryptAES_InvalidClientPubkey(t *testing.T) {
	cfg := config.Env{
		Basic: config.Basic{
			MosaviServiceNpub: "81a463ffc5fc49e9821f9f1a2df2e8566540b338f2b3bd29d8f59e0422090a3a",
			MosaviServiceNesc: "eba0f3ed6267186bec0f49dac6898dc44098dcd3a09d3b3bb40eaadabd7247cf",
		},
	}

	content := []byte("test content")
	invalidPubkey := "invalid_pubkey_hex"

	_, err := encrypt2.HybridEncryptAES(content, invalidPubkey, cfg)
	if err == nil {
		t.Error("Expected error with invalid client public key, but got none")
	}
}

func TestHybridDecryptAES_InvalidWire(t *testing.T) {
	cfg := config.Env{
		Basic: config.Basic{
			MosaviServiceNpub: "81a463ffc5fc49e9821f9f1a2df2e8566540b338f2b3bd29d8f59e0422090a3a",
			MosaviServiceNesc: "eba0f3ed6267186bec0f49dac6898dc44098dcd3a09d3b3bb40eaadabd7247cf",
		},
	}

	clientPubkeyHex := "0569bfc7a103ede7a44b78d4c97f7d6d4cb1a809c42b9929468bbed1fac71282"

	tests := []struct {
		name string
		wire encrypt2.Wire
	}{
		{
			name: "missing EK",
			wire: encrypt2.Wire{
				Header: struct {
					EK string `json:"ek"`
				}{
					EK: "",
				},
				Body: struct {
					CT string `json:"ct"`
					IV string `json:"iv,omitempty"`
				}{
					CT: "dGVzdGN0MTIzNDU2Nzg=",
					IV: "",
				},
			},
		},
		{
			name: "missing CT",
			wire: encrypt2.Wire{
				Header: struct {
					EK string `json:"ek"`
				}{
					EK: "valid_encrypted_key",
				},
				Body: struct {
					CT string `json:"ct"`
					IV string `json:"iv,omitempty"`
				}{
					CT: "",
					IV: "",
				},
			},
		},
		{
			name: "invalid base64 CT",
			wire: encrypt2.Wire{
				Header: struct {
					EK string `json:"ek"`
				}{
					EK: "valid_encrypted_key",
				},
				Body: struct {
					CT string `json:"ct"`
					IV string `json:"iv,omitempty"`
				}{
					CT: "invalid_base64!@#",
					IV: "",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := encrypt2.HybridDecryptAES(tt.wire.Header.EK, tt.wire.Body.CT, clientPubkeyHex, cfg)
			if err == nil {
				t.Error("Expected error with invalid wire, but got none")
			}
		})
	}
}

func TestHybridEncryptDecryptAES_ConsistentResults(t *testing.T) {
	cfg := config.Env{
		Basic: config.Basic{
			MosaviServiceNpub: "81a463ffc5fc49e9821f9f1a2df2e8566540b338f2b3bd29d8f59e0422090a3a",
			MosaviServiceNesc: "eba0f3ed6267186bec0f49dac6898dc44098dcd3a09d3b3bb40eaadabd7247cf",
		},
	}

	clientPubkeyHex := "0569bfc7a103ede7a44b78d4c97f7d6d4cb1a809c42b9929468bbed1fac71282"
	content := []byte("Consistent test content")

	// Encrypt the same content multiple times
	var wires []encrypt2.Wire
	for i := 0; i < 3; i++ {
		wire, err := encrypt2.HybridEncryptAES(content, clientPubkeyHex, cfg)
		if err != nil {
			t.Fatalf("Encryption %d failed: %v", i, err)
		}
		wires = append(wires, wire)
	}

	// Each encryption should produce different ciphertext (due to random key and IV)
	for i := 0; i < len(wires); i++ {
		for j := i + 1; j < len(wires); j++ {
			if wires[i].Body.CT == wires[j].Body.CT {
				t.Error("Expected different ciphertext for each encryption")
			}
			if wires[i].Header.EK == wires[j].Header.EK {
				t.Error("Expected different encrypted key for each encryption")
			}
		}
	}

	// But all should decrypt to the same content
	for i, wire := range wires {
		decrypted, err := encrypt2.HybridDecryptAES(wire.Header.EK, wire.Body.CT, clientPubkeyHex, cfg)
		if err != nil {
			t.Fatalf("Decryption %d failed: %v", i, err)
		}
		if string(decrypted) != string(content) {
			t.Errorf("Decryption %d: expected %q, got %q", i, string(content), string(decrypted))
		}
	}
}

func TestHybridEncryptDecryptAES_CTFormat(t *testing.T) {
	cfg := config.Env{
		Basic: config.Basic{
			MosaviServiceNpub: "81a463ffc5fc49e9821f9f1a2df2e8566540b338f2b3bd29d8f59e0422090a3a",
			MosaviServiceNesc: "eba0f3ed6267186bec0f49dac6898dc44098dcd3a09d3b3bb40eaadabd7247cf",
		},
	}

	clientPubkeyHex := "0569bfc7a103ede7a44b78d4c97f7d6d4cb1a809c42b9929468bbed1fac71282"
	content := []byte("Test CT format")

	wire, err := encrypt2.HybridEncryptAES(content, clientPubkeyHex, cfg)
	if err != nil {
		t.Fatalf("HybridEncryptAES failed: %v", err)
	}

	// Verify CT is a valid base64 string (EncryptionByAes returns simple base64)
	if !isValidBase64(wire.Body.CT) {
		t.Errorf("Expected CT to be valid base64, got %q", wire.Body.CT)
	}

	// Verify CT is not empty
	if wire.Body.CT == "" {
		t.Error("Expected non-empty CT")
	}

	// Verify CT length is reasonable (should be longer than original content due to encryption)
	if len(wire.Body.CT) < len(content) {
		t.Errorf("Expected encrypted CT to be longer than original content. CT: %d bytes, content: %d bytes", len(wire.Body.CT), len(content))
	}
}

// Helper function to check if a string is valid base64
func isValidBase64(s string) bool {
	// Simple check - valid base64 characters
	for _, c := range s {
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=') {
			return false
		}
	}
	return true
}
