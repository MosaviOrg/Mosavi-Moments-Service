package encrypt

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
)

// A conversation key that cannot be computed gives ErrConversationKey; neither the error nor the log contains the
// service private key or the full client public key (go-nostr's own error text contains both). The keys are freshly
// generated placeholders; the invalid ones are out of the secp256k1 range or not hex.
func TestConversationKeyErrorCarriesNoKeyMaterial(t *testing.T) {
	const (
		validServiceKey = "f4d887d6d2a09b3171df7974b0cc82b52727e9d9edcfad7ba392c543dc3c42f7"
		validClientKey  = "75f44a3dfe452b4f8f74e03fe426be73fe1f2f2d1bf9450c7420cc1b3e30e4ec" // the service key is checked first
		zeroKey         = "0000000000000000000000000000000000000000000000000000000000000000"
		overflowKey     = "fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff0"
		offCurvePubkey  = "fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff1"
		notHexPubkey    = "zz5c7a2d9b3e41f08c6d2a7e19b4f3c05d8e2a6b1f7c3d9e04a5b6c7d8e9f0a1"
	)

	cases := []struct {
		name, serviceKey, clientPubkey string
		secrets                        []string
	}{
		{name: "service key zero", serviceKey: zeroKey, clientPubkey: validClientKey, secrets: []string{zeroKey, validClientKey}},
		{name: "service key above the curve order", serviceKey: overflowKey, clientPubkey: validClientKey, secrets: []string{overflowKey, validClientKey}},
		{name: "client pubkey not on the curve", serviceKey: validServiceKey, clientPubkey: offCurvePubkey, secrets: []string{validServiceKey, offCurvePubkey}},
		{name: "client pubkey not hex", serviceKey: validServiceKey, clientPubkey: notHexPubkey, secrets: []string{validServiceKey, notHexPubkey}},
	}

	var logs bytes.Buffer

	prev := log.Writer()
	log.SetOutput(&logs)

	t.Cleanup(func() { log.SetOutput(prev) })

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()

			cfg := config.Env{Basic: config.Basic{MosaviServiceNesc: tc.serviceKey}}

			var errs []error

			_, err := Nip44Encrypt([]byte("payload"), tc.clientPubkey, cfg)
			errs = append(errs, err)
			_, err = Nip44Decrypt("AgAAAA==", tc.clientPubkey, cfg)
			errs = append(errs, err)
			_, err = HybridEncryptAES([]byte("payload"), tc.clientPubkey, cfg)
			errs = append(errs, err)
			_, err = HybridDecryptAES("AgAAAA==", "ct", tc.clientPubkey, cfg)
			errs = append(errs, err)

			for i, err := range errs {
				if !errors.Is(err, ErrConversationKey) {
					t.Fatalf("call %d: err = %v, want ErrConversationKey", i, err)
				}

				for _, secret := range tc.secrets {
					if strings.Contains(err.Error(), secret) {
						t.Fatalf("call %d: error text contains a key: %q", i, err.Error())
					}
				}
			}

			for _, secret := range tc.secrets {
				if strings.Contains(logs.String(), secret) {
					t.Fatalf("log contains a key: %q", logs.String())
				}
			}
		})
	}
}
