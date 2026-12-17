package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/spf13/viper"
)

var EnvConfig = Env{}

type Env struct {
	Sql           DB
	Redis         Redis
	Basic         Basic
	Switchboard   Switchboard
	TableSharding TableSharding
	Revoke        Revoke
	PostView      PostView
	Relations     Relations
}

// DefaultMaxRelationItemsPerRequest is the default of Relations.MaxItemsPerRequest.
const DefaultMaxRelationItemsPerRequest = 20000

// DefaultMaxRelationsPerUser is the default of Relations.MaxPerUser.
const DefaultMaxRelationsPerUser = 20000

// Relations limits the friend / block report (POST /v1/moments/privacy/relations).
// Without a [Relations] section every field is zero = the defaults.
type Relations struct {
	// MaxItemsPerRequest is the maximum number of items in one report, friendRelations and blockRelations together.
	// A larger report is refused as a whole (code 8755) before anything is stored. The Mosavi apps report the whole
	// contact list (friends and blocked contacts) in one request on first use, so keep it above the largest contact
	// list you expect. 0 or negative = DefaultMaxRelationItemsPerRequest.
	MaxItemsPerRequest int
	// MaxPerUser is the maximum number of relations stored for one user: one per pubkey the user ever reported as a
	// friend or as blocked. A relation the user later removed keeps its row (it records when it was removed, so that an
	// older report arriving late cannot bring it back) and still counts. An upsert report that would add rows beyond
	// the limit is refused as a whole (code 8755) before anything is stored; updates of stored relations are always
	// accepted. The mutual-friend list considers at most this many of the user's friend relations.
	// 0 or negative = DefaultMaxRelationsPerUser.
	MaxPerUser int
}

// EffectiveMaxItemsPerRequest returns the limit in effect.
func (r Relations) EffectiveMaxItemsPerRequest() int {
	if r.MaxItemsPerRequest <= 0 {
		return DefaultMaxRelationItemsPerRequest
	}

	return r.MaxItemsPerRequest
}

// EffectiveMaxPerUser returns the per-user limit in effect.
func (r Relations) EffectiveMaxPerUser() int {
	if r.MaxPerUser <= 0 {
		return DefaultMaxRelationsPerUser
	}

	return r.MaxPerUser
}

// PostView controls the view-permission check of posts.
// Post detail, the interaction list of a post and liking / commenting on / replying to a post apply the same rule as a
// user's profile page: the author; not blocked by the author; a mutual friend within the author's "friends may see the
// last N days" setting; anyone else only when the author lets strangers see the last ten posts and the post is one of
// them. The interaction list shows the same likes and comments as post detail. The friends feed applies each author's
// "last N days" setting.
// Without a [PostView] section Mode is empty = enforce. Use shadow (responses unchanged, the posts that would be refused
// or hidden are only logged) to measure the effect before switching an existing deployment. The environment variable
// POST_VIEW_MODE, when set, overrides the file / ENV_CONTENTS value.
type PostView struct {
	// Mode is off (no check, behaviour unchanged), shadow (log only) or enforce (default: a post the visitor may not
	// see is answered like a missing post, and the friends feed is filtered).
	Mode string
}

const (
	PostViewModeOff     = "off"
	PostViewModeShadow  = "shadow"
	PostViewModeEnforce = "enforce"
)

// EffectiveMode returns the mode in effect; empty = enforce.
func (p PostView) EffectiveMode() string {
	if p.Mode == "" {
		return PostViewModeEnforce
	}

	return p.Mode
}

// normalizePostViewMode trims and lower-cases the mode; ok=false for an unknown value.
func normalizePostViewMode(mode string) (string, bool) {
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case "", PostViewModeOff, PostViewModeShadow, PostViewModeEnforce:
		return m, true
	}

	return "", false
}

// Revoke controls revoking the author's own v1 download links after a post is deleted.
// Without a [Revoke] section every field is zero = Enabled=false = no reference lookups and no calls to the download
// service (behaviour unchanged).
type Revoke struct {
	// Enabled is the master switch.
	Enabled bool
	// Endpoint is the internal base address of the download service (no path), e.g. http://file-service.internal:8015.
	// Empty = no calls.
	Endpoint string
	// InternalToken is sent as the X-Internal-Token request header; set it to the same value as the download service's
	// internal token when that is configured.
	InternalToken string
	// TimeoutMs is the timeout of one call to the download service in milliseconds. 0 = 3000.
	TimeoutMs int
}

type Basic struct {
	Env string
	// LogLevel is debug, info, warn or error; empty = the level of Env (release: info, debug / test: debug).
	// The environment variable LOG_LEVEL, when set, overrides it.
	LogLevel              string
	HttpAddress           string
	MosaviServiceNpub     string
	MosaviServiceNesc     string
	MaxForwardConcurrency int
}

// Switchboard: SwitchboardCategories (or the single-value SwitchboardCategory) is required. Upstream messages
// (client_message / presence) are read from the svcstream stream gwsvc:stream:{first category}, and downstream pushes are
// written to the ws-gateway shard stream; both live in Redis.SwitchboardDB.
type Switchboard struct {
	SwitchboardCategories []string
	SwitchboardCategory   string
}

func (b *Basic) IsRelease() bool {
	return b.Env == "release"
}

func (b *Basic) IsDebug() bool {
	return b.Env == "debug"
}

func (b *Basic) IsTest() bool {
	return b.Env == "test"
}

type DB struct {
	Host     string
	User     string
	Password string
	Database string
	Schema   string
	Port     string
	SSLMode  string
	Timezone string
}

type Redis struct {
	Host          string
	Port          string
	Password      string
	MomentsDB     int
	SwitchboardDB int
	TLS           bool
}

// TableSharding table sharding settings
type TableSharding struct {
	Strategy     string `mapstructure:"Strategy"`     // static | dynamic
	StartYear    int    `mapstructure:"StartYear"`    // start year
	StartMonth   int    `mapstructure:"StartMonth"`   // start month
	PeriodMonths int    `mapstructure:"PeriodMonths"` // months per shard period
}

func init() {
	viper.SetConfigName("env")
	viper.SetConfigType("toml")
	viper.AddConfigPath(".")
	viper.AddConfigPath("../../")
}

// NewEnv is LoadEnv for callers that cannot handle an error (tests): it panics with the error text, which never
// contains a key.
func NewEnv() Env {
	env, err := LoadEnv()
	if err != nil {
		panic(err.Error())
	}
	return env
}

// LoadEnv prefers ENV_CONTENTS, injected by the container platform from the secret store (the whole env.toml text, in TOML format),
// and parses it from memory without writing it to disk or an image layer; without this variable (local development) it falls back to the env.toml file.
// The environment variables POST_VIEW_MODE (when set) and LOG_LEVEL (when not empty) override PostView.Mode and
// Basic.LogLevel.
// The error never contains the service key.
func LoadEnv() (Env, error) {
	if contents := strings.TrimSpace(os.Getenv("ENV_CONTENTS")); contents != "" {
		if err := viper.ReadConfig(strings.NewReader(contents)); err != nil {
			return EnvConfig, fmt.Errorf("parse ENV_CONTENTS: %w", err)
		}
	} else if err := viper.ReadInConfig(); err != nil {
		return EnvConfig, fmt.Errorf("read env.toml: %w", err)
	}
	if err := viper.Unmarshal(&EnvConfig); err != nil {
		return EnvConfig, fmt.Errorf("decode configuration: %w", err)
	}

	if v, ok := os.LookupEnv("POST_VIEW_MODE"); ok {
		EnvConfig.PostView.Mode = v
	}

	if v := strings.TrimSpace(os.Getenv("LOG_LEVEL")); v != "" {
		EnvConfig.Basic.LogLevel = v
	}

	mode, ok := normalizePostViewMode(EnvConfig.PostView.Mode)
	if !ok {
		// A misspelt switch must not silently become another mode.
		return EnvConfig, fmt.Errorf("invalid PostView mode %q (want off / shadow / enforce)", EnvConfig.PostView.Mode)
	}

	EnvConfig.PostView.Mode = mode

	// Every encrypted request, response and push needs the service key: refuse to start without a usable one
	if err := ValidateServiceKey(EnvConfig.Basic.MosaviServiceNesc); err != nil {
		return EnvConfig, fmt.Errorf("invalid Basic.MosaviServiceNesc: %w", err)
	}

	return EnvConfig, nil
}

// ValidateServiceKey checks that hexKey is a usable secp256k1 private key: 64 hex characters whose value is in
// [1, n-1]. The error never contains the key.
func ValidateServiceKey(hexKey string) error {
	raw, err := hex.DecodeString(hexKey)
	if err != nil || len(raw) != 32 {
		return errors.New("the service private key must be 64 hex characters")
	}

	var scalar btcec.ModNScalar
	if overflow := scalar.SetByteSlice(raw); overflow || scalar.IsZero() {
		return errors.New("the service private key is not a valid secp256k1 private key (zero or not below the curve order)")
	}

	return nil
}
