package infra

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/sharding"
)

type Config struct {
	Addr string `toml:"addr"`
	User string `toml:"user"`
	Pass string `toml:"pass"`
	Name string `toml:"name"`
}

type MomentsClient struct {
	DB          *gorm.DB
	TableRouter *TableRouter
}

func NewMomentsClient(config config.Env) *MomentsClient {
	db := GenMomentsClient(config, config.Sql.Schema)

	// Create the table router
	tableRouter := NewTableRouter(db, config)

	// Initialize the required sharded tables
	if err := tableRouter.InitializeTables(); err != nil {
		log.Errorf("failed to initialize sharded tables: %v", err)
	}

	return &MomentsClient{
		DB:          db,
		TableRouter: tableRouter,
	}
}

func GenMomentsClient(config config.Env, schema string) *gorm.DB {
	dsn := buildDSN(config, schema)
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		// Through the service logger; SQL is written with placeholders, never with bound values
		Logger: newGormLogger(),
	})
	if err != nil {
		log.Fatalf("failed to open the database: %s", logmask.Error(err))
	}
	// Register the sharding plugin and create the relations shard tables
	if err := SetupRelationsShards(db); err != nil {
		log.Fatalf("failed to register the sharding plugin: %s", logmask.Error(err))
	}

	// Create tables automatically
	autoMigratePrivacySettings(db)
	// Note: the Posts-related tables are not created here because they are sharded tables managed by TableRouter

	log.Infof("database initialized")
	return db
}

// buildDSN returns the connection URL. It is built with net/url, so that any character of the user, the password or
// the database name (@ / ? % : # space ...) is escaped and cannot change the meaning of the URL. Never log it.
func buildDSN(config config.Env, schema string) string {
	envSql := config.Sql
	query := url.Values{}
	query.Set("sslmode", envSql.SSLMode)
	query.Set("timezone", envSql.Timezone)
	if schema != "" {
		query.Set("search_path", schema)
	}
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(envSql.User, envSql.Password),
		Host:     net.JoinHostPort(envSql.Host, envSql.Port),
		Path:     "/" + envSql.Database,
		RawQuery: query.Encode(),
	}
	return dsn.String()
}

// relationsShardChars are the possible first characters of a relations shard: the rows of pubkey P live in
// relations_<lower-case first character of P>.
const relationsShardChars = "abcdefghijklmnopqrstuvwxyz0123456789"

// relationsShardSuffix returns the shard suffix ("_a" ... "_9") of the relations rows whose pubkey column is pubkey.
func relationsShardSuffix(pubkey string) (string, bool) {
	if pubkey == "" {
		return "", false
	}
	c := rune(strings.ToLower(pubkey)[0])
	if !strings.ContainsRune(relationsShardChars, c) {
		return "", false
	}
	return fmt.Sprintf("_%c", c), true
}

// RelationsShardTable returns the shard table that holds the relations rows whose pubkey column is pubkey, the same
// table the sharding plugin routes `pubkey = ?` to. ok=false when pubkey maps to no shard (it then has no rows).
func RelationsShardTable(pubkey string) (table string, ok bool) {
	suffix, ok := relationsShardSuffix(pubkey)
	if !ok {
		return "", false
	}
	return "relations" + suffix, true
}

// RelationsShard is one relations shard table and the first characters of the pubkeys whose rows it holds.
type RelationsShard struct {
	Table      string
	FirstChars []string // the shard character and, for a letter, its upper case
}

// RelationsShards lists every relations shard table (the same routing as RelationsShardTable for ASCII pubkeys).
func RelationsShards() []RelationsShard {
	shards := make([]RelationsShard, 0, len(relationsShardChars))
	for _, c := range relationsShardChars {
		first := []string{string(c)}
		if upper := strings.ToUpper(string(c)); upper != string(c) {
			first = append(first, upper)
		}
		shards = append(shards, RelationsShard{Table: fmt.Sprintf("relations_%c", c), FirstChars: first})
	}
	return shards
}

func buildShardingConfig() sharding.Config {
	shardChars := relationsShardChars
	suffixList := make([]string, 0, len(shardChars))
	for _, c := range shardChars {
		suffixList = append(suffixList, fmt.Sprintf("_%c", c))
	}

	return sharding.Config{
		ShardingKey:    "pubkey",
		NumberOfShards: uint(len(shardChars)),

		ShardingSuffixs: func() []string {
			return suffixList
		},

		// Use the first character of the pubkey as the shard suffix
		ShardingAlgorithm: func(value any) (string, error) {
			s, ok := value.(string)
			if !ok || len(s) == 0 {
				return "", fmt.Errorf("invalid pubkey value: %v", value)
			}
			suffix, ok := relationsShardSuffix(s)
			if !ok {
				return "", fmt.Errorf("invalid sharding char: %c", rune(strings.ToLower(s)[0]))
			}
			return suffix, nil
		},

		// Use the primary-key fallback algorithm
		ShardingAlgorithmByPrimaryKey: func(id int64) string {
			node := id >> 12 & 0x1F // take the snowflake node id
			idx := int(node) % len(shardChars)
			return fmt.Sprintf("_%c", shardChars[idx])
		},

		PrimaryKeyGenerator: sharding.PKSnowflake,
	}
}

// SetupRelationsShards registers the sharding plugin that routes the "relations" table to relations_<first character
// of pubkey> on db, and creates the shard tables (with their unique (pubkey, target_pubkey) constraint).
func SetupRelationsShards(db *gorm.DB) error {
	if err := db.Use(sharding.Register(buildShardingConfig(), "relations")); err != nil {
		return err
	}

	autoMigrateRelationsShards(db)

	return nil
}

func autoMigrateRelationsShards(db *gorm.DB) {
	chars := "abcdefghijklmnopqrstuvwxyz0123456789"
	failed := 0
	for _, c := range chars {
		tableName := fmt.Sprintf("relations_%c", c)
		// step 1: auto-migrate the table schema
		err := db.Table(tableName).Migrator().AutoMigrate(&modelGorm.Relation{})
		if err != nil {
			failed++
			log.Errorf("failed to auto-migrate table %s: %v", tableName, err)
		}
		// step 2: create the composite index. The existence check is limited to this table (resolved through the
		// search_path): constraint names are only unique per schema, so a same-named constraint in another schema of
		// the database must not make this table skip it.
		constraintName := tableName + "_pubkey_relation_pubkey_key"
		sql := fmt.Sprintf(`
			DO $$
			BEGIN
				IF NOT EXISTS (
					SELECT 1
					FROM pg_constraint
					WHERE conname = '%s' AND conrelid = '%s'::regclass
				) THEN
					ALTER TABLE %s
					ADD CONSTRAINT %s UNIQUE (pubkey, target_pubkey);
				END IF;
			END$$;
		`, constraintName, tableName, tableName, constraintName)
		if err := db.Exec(sql).Error; err != nil {
			failed++
			log.Errorf("failed to ensure unique constraint on %s: %v", tableName, err)
		}
	}
	log.Infof("relations shard tables migrated: tables=%d, failures=%d", len(chars), failed)
}

func autoMigratePrivacySettings(db *gorm.DB) {
	// Automatically migrate the privacy_settings table
	err := db.Migrator().AutoMigrate(&modelGorm.PrivacySetting{})
	if err != nil {
		log.Errorf("failed to auto-migrate table privacy_settings: %v", err)
	} else {
		log.Infof("table privacy_settings migrated")
	}
}

// CheckDatabaseConnection tests whether the database connection is alive. It does not log: the error names the
// table and is logged once by the caller.
func CheckDatabaseConnection(client *MomentsClient) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	chars := "abcdefghijklmnopqrstuvwxyz0123456789"
	for _, c := range chars {
		table := fmt.Sprintf("relations_%c", c)

		var result modelGorm.Relation
		err := client.DB.WithContext(ctx).
			Table(table).
			Where("pubkey = ?", "check_ping").
			Limit(1).
			Take(&result).Error

		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("table %s check failed: %w", table, err)
		}
	}
	return nil
}
