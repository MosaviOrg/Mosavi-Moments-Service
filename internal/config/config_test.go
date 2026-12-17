package config

import (
	"net"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

// testServiceKey is a freshly generated placeholder service key.
const testServiceKey = "e6f2da4db6ee9a8976d5f296f0eff15b3478a5f679596aad46a7963abf4189c4"

const testBasic = "[Basic]\nEnv = \"release\"\nMosaviServiceNesc = \"" + testServiceKey + "\"\n"

func TestNewEnvReadsEnvContents(t *testing.T) {
	t.Setenv("ENV_CONTENTS", testBasic)
	if cfg := NewEnv(); cfg.Basic.Env != "release" {
		t.Fatalf("ENV_CONTENTS not loaded: %+v", cfg.Basic)
	}
}

// [PostView] Mode: enforce by default; POST_VIEW_MODE overrides the file; an unknown value stops start-up.
func TestNewEnvPostViewMode(t *testing.T) {
	t.Setenv("ENV_CONTENTS", testBasic)
	EnvConfig.PostView = PostView{}

	if got := NewEnv().PostView.EffectiveMode(); got != PostViewModeEnforce {
		t.Fatalf("default mode = %q, want enforce", got)
	}

	t.Setenv("ENV_CONTENTS", testBasic+"[PostView]\nMode = \"off\"\n")
	t.Setenv("POST_VIEW_MODE", " Enforce ")

	if got := NewEnv().PostView.EffectiveMode(); got != PostViewModeEnforce {
		t.Fatalf("env override mode = %q, want enforce", got)
	}

	t.Setenv("POST_VIEW_MODE", "enforced")

	defer func() {
		if recover() == nil {
			t.Fatal("invalid POST_VIEW_MODE accepted")
		}
	}()

	NewEnv()
}

// The service key is checked at start-up; the error never contains the key.
func TestValidateServiceKey(t *testing.T) {
	if err := ValidateServiceKey(testServiceKey); err != nil {
		t.Fatalf("valid key refused: %v", err)
	}

	invalid := []string{
		"",
		"<service-private-key-hex>",
		testServiceKey[:62],
		testServiceKey + "00",
		"zz" + testServiceKey[2:],
		strings.Repeat("0", 64),
		"fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141", // the curve order n
		strings.Repeat("f", 64),
	}

	for _, key := range invalid {
		err := ValidateServiceKey(key)
		if err == nil {
			t.Errorf("key %q accepted", key)
			continue
		}

		if key != "" && strings.Contains(err.Error(), key) {
			t.Errorf("error contains the key: %q", err.Error())
		}
	}
}

func TestNewEnvRefusesInvalidServiceKey(t *testing.T) {
	t.Setenv("ENV_CONTENTS", "[Basic]\nEnv = \"release\"\nMosaviServiceNesc = \"<service-private-key-hex>\"\n")

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("invalid service key accepted at start-up")
		}

		if strings.Contains(r.(string), "<service-private-key-hex>") {
			t.Fatalf("panic message contains the key: %v", r)
		}
	}()

	NewEnv()
}

// [Relations] MaxItemsPerRequest: read from the file; missing, 0 or negative = the default.
func TestNewEnvRelationsMaxItemsPerRequest(t *testing.T) {
	t.Setenv("ENV_CONTENTS", testBasic)
	EnvConfig = Env{} // NewEnv decodes into the package variable, which keeps values of earlier tests

	if got := NewEnv().Relations.EffectiveMaxItemsPerRequest(); got != DefaultMaxRelationItemsPerRequest {
		t.Fatalf("default = %d, want %d", got, DefaultMaxRelationItemsPerRequest)
	}

	t.Setenv("ENV_CONTENTS", testBasic+"[Relations]\nMaxItemsPerRequest = 123\n")

	if got := NewEnv().Relations.EffectiveMaxItemsPerRequest(); got != 123 {
		t.Fatalf("configured = %d, want 123", got)
	}

	EnvConfig = Env{}
	t.Setenv("ENV_CONTENTS", testBasic+"[Relations]\nMaxItemsPerRequest = -1\n")

	if got := NewEnv().Relations.EffectiveMaxItemsPerRequest(); got != DefaultMaxRelationItemsPerRequest {
		t.Fatalf("negative = %d, want the default", got)
	}
}

// The sample configuration listens on loopback only: the service trusts the Pubkey header, so only the gateway may
// reach it.
func TestSampleConfigListensOnLoopback(t *testing.T) {
	v := viper.New()
	v.SetConfigFile("../../env.example.toml")

	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}

	addr := v.GetString("Basic.HttpAddress")

	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("Basic.HttpAddress %q: %v", addr, err)
	}

	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("sample Basic.HttpAddress = %q, want a loopback address", addr)
	}
}

// [Relations] MaxPerUser: read from the file; missing, 0 or negative = the default.
func TestNewEnvRelationsMaxPerUser(t *testing.T) {
	t.Setenv("ENV_CONTENTS", testBasic)
	EnvConfig = Env{} // NewEnv decodes into the package variable, which keeps values of earlier tests

	if got := NewEnv().Relations.EffectiveMaxPerUser(); got != DefaultMaxRelationsPerUser {
		t.Fatalf("default = %d, want %d", got, DefaultMaxRelationsPerUser)
	}

	t.Setenv("ENV_CONTENTS", testBasic+"[Relations]\nMaxPerUser = 321\n")

	if got := NewEnv().Relations.EffectiveMaxPerUser(); got != 321 {
		t.Fatalf("configured = %d, want 321", got)
	}

	EnvConfig = Env{}
	t.Setenv("ENV_CONTENTS", testBasic+"[Relations]\nMaxPerUser = -5\n")

	if got := NewEnv().Relations.EffectiveMaxPerUser(); got != DefaultMaxRelationsPerUser {
		t.Fatalf("negative = %d, want the default", got)
	}
}

// Basic.LogLevel: read from the file; LOG_LEVEL overrides it.
func TestLoadEnvLogLevel(t *testing.T) {
	t.Setenv("ENV_CONTENTS", testBasic+"LogLevel = \"warn\"\n")
	t.Setenv("LOG_LEVEL", "")
	EnvConfig = Env{}
	env, err := LoadEnv()
	if err != nil || env.Basic.LogLevel != "warn" {
		t.Fatalf("LogLevel = %q, %v; want warn", env.Basic.LogLevel, err)
	}

	t.Setenv("LOG_LEVEL", "debug")
	EnvConfig = Env{}
	if env, err = LoadEnv(); err != nil || env.Basic.LogLevel != "debug" {
		t.Fatalf("LOG_LEVEL override: LogLevel = %q, %v; want debug", env.Basic.LogLevel, err)
	}
}

// LoadEnv returns start-up errors instead of panicking; the error never contains the key.
func TestLoadEnvReturnsErrors(t *testing.T) {
	t.Setenv("ENV_CONTENTS", "[Basic]\nEnv = \"release\"\nMosaviServiceNesc = \"<service-private-key-hex>\"\n")
	EnvConfig = Env{}
	_, err := LoadEnv()
	if err == nil || strings.Contains(err.Error(), "<service-private-key-hex>") {
		t.Fatalf("err = %v", err)
	}
}
