package service

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// The friend / block report is limited to [Relations] MaxItemsPerRequest items (friend and block items together).
// Pubkeys are random.

func relationsTestPubkey(t *testing.T) string {
	t.Helper()

	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}

	return hex.EncodeToString(b)
}

func relationItems(t *testing.T, n int) []req.RelationItem {
	t.Helper()

	items := make([]req.RelationItem, n)
	for i := range items {
		items[i] = req.RelationItem{Pubkey: relationsTestPubkey(t), UpdatedAt: time.Now().UnixMilli()}
	}

	return items
}

func TestRelationsMaxItemsPerRequestDefault(t *testing.T) {
	cases := []struct {
		configured, want int
	}{
		{0, config.DefaultMaxRelationItemsPerRequest},
		{-1, config.DefaultMaxRelationItemsPerRequest},
		{5, 5},
		{50000, 50000},
	}
	for _, tc := range cases {
		s := NewRelationsService(nil, config.Env{Relations: config.Relations{MaxItemsPerRequest: tc.configured}})
		if s.MaxItemsPerRequest != tc.want {
			t.Fatalf("configured %d: limit %d, want %d", tc.configured, s.MaxItemsPerRequest, tc.want)
		}
	}
}

// The repository is nil: an oversized report must be refused before anything is read or stored
func TestReportRelationsRefusesOversizedReport(t *testing.T) {
	s := &RelationsService{MaxItemsPerRequest: 3}
	pubkey := relationsTestPubkey(t)

	for _, method := range []string{"upsert", "delete"} {
		for _, split := range [][2]int{{4, 0}, {0, 4}, {2, 2}, {3, 1}} {
			err := s.ReportRelations(apicontext.New(), pubkey, req.ReportRelationsRequest{
				Method:          method,
				FriendRelations: relationItems(t, split[0]),
				BlockRelations:  relationItems(t, split[1]),
			})
			if !errors.Is(err, xerror.ErrRelationsTooManyItems) {
				t.Fatalf("%s %v: err = %v, want ErrRelationsTooManyItems", method, split, err)
			}
		}
	}
}

// Needs PostgreSQL: skipped when MOMENTS_TEST_PG_DSN is not set; creates and drops its own schema relations_limit_test.
func TestReportRelationsLimitPG(t *testing.T) {
	dsn := os.Getenv("MOMENTS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("MOMENTS_TEST_PG_DSN not set")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}

	sqlDB.SetMaxOpenConns(1) // SET search_path only applies to the current connection

	const schema = "relations_limit_test"

	for _, stmt := range []string{`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`, `CREATE SCHEMA ` + schema, `SET search_path TO ` + schema} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	t.Cleanup(func() {
		db.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
		_ = sqlDB.Close()
	})

	if err := infra.SetupRelationsShards(db); err != nil {
		t.Fatal(err)
	}

	env := config.Env{Relations: config.Relations{MaxItemsPerRequest: 30}}
	relationsRepo := repo.NewRelationsRepo(&infra.MomentsClient{DB: db}, env)
	s := NewRelationsService(relationsRepo, env)
	ctx := apicontext.New()

	stored := func(pubkey string) int64 {
		t.Helper()

		var n int64
		if err := db.Model(&modelGorm.Relation{}).Where("pubkey = ?", pubkey).Count(&n).Error; err != nil {
			t.Fatal(err)
		}

		return n
	}

	// At the limit: accepted and stored
	atLimit := relationsTestPubkey(t)
	if err := s.ReportRelations(ctx, atLimit, req.ReportRelationsRequest{
		Method: "upsert", FriendRelations: relationItems(t, 20), BlockRelations: relationItems(t, 10),
	}); err != nil {
		t.Fatalf("report at the limit refused: %v", err)
	}

	if n := stored(atLimit); n != 30 {
		t.Fatalf("stored %d relations, want 30", n)
	}

	// One over the limit: refused, nothing stored
	overLimit := relationsTestPubkey(t)

	err = s.ReportRelations(ctx, overLimit, req.ReportRelationsRequest{
		Method: "upsert", FriendRelations: relationItems(t, 21), BlockRelations: relationItems(t, 10),
	})
	if !errors.Is(err, xerror.ErrRelationsTooManyItems) {
		t.Fatalf("err = %v, want ErrRelationsTooManyItems", err)
	}

	if n := stored(overLimit); n != 0 {
		t.Fatalf("stored %d relations of a refused report", n)
	}
}
