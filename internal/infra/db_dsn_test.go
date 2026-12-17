package infra

import (
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/jackc/pgx/v5/pgconn"
)

// Any character of the user, the password, the database name or the schema survives the connection URL: the driver
// parses back exactly the configured values.
func TestBuildDSNRoundTripsSpecialCharacters(t *testing.T) {
	cases := []config.DB{
		{Host: "db.internal", Port: "5432", User: "app", Password: "p@ss/w?rd%:#x y&z=1", Database: "moments", SSLMode: "disable", Timezone: "UTC"},
		{Host: "127.0.0.1", Port: "6543", User: "us@er:x/y", Password: "%41%%2F@@::", Database: "my db/x?y", SSLMode: "disable", Timezone: "Asia/Tokyo"},
		{Host: "::1", Port: "5432", User: "app", Password: "", Database: "moments", SSLMode: "disable", Timezone: "UTC"},
	}
	for _, db := range cases {
		dsn := buildDSN(config.Env{Sql: db}, "app_schema,public")
		cfg, err := pgconn.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("ParseConfig(%+v): %v", db, err)
		}
		if cfg.User != db.User || cfg.Password != db.Password || cfg.Database != db.Database {
			t.Errorf("round trip of %+v: user=%q password=%q database=%q", db, cfg.User, cfg.Password, cfg.Database)
		}
		if cfg.Host != db.Host || strings.TrimSpace(db.Port) != "" && int(cfg.Port) == 0 {
			t.Errorf("round trip of %+v: host=%q port=%d", db, cfg.Host, cfg.Port)
		}
		if cfg.RuntimeParams["timezone"] != db.Timezone || cfg.RuntimeParams["search_path"] != "app_schema,public" {
			t.Errorf("round trip of %+v: runtime params %v", db, cfg.RuntimeParams)
		}
		if cfg.TLSConfig != nil {
			t.Errorf("sslmode=disable must not configure TLS")
		}
	}
}

func TestBuildDSNWithoutSchema(t *testing.T) {
	dsn := buildDSN(config.Env{Sql: config.DB{Host: "h", Port: "5432", User: "u", Password: "p", Database: "d", SSLMode: "disable", Timezone: "UTC"}}, "")
	cfg, err := pgconn.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.RuntimeParams["search_path"]; ok {
		t.Errorf("search_path set without a schema: %v", cfg.RuntimeParams)
	}
}
