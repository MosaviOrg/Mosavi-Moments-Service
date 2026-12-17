package service

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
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

// The relations stored per user are limited to [Relations] MaxPerUser. Needs PostgreSQL: skipped when
// MOMENTS_TEST_PG_DSN is not set; creates and drops its own schemas relations_per_user_test and
// relations_per_user_conc_test. Pubkeys are random.

func TestRelationsMaxPerUserDefault(t *testing.T) {
	for _, tc := range []struct{ configured, want int }{
		{0, config.DefaultMaxRelationsPerUser},
		{-1, config.DefaultMaxRelationsPerUser},
		{7, 7},
	} {
		env := config.Env{Relations: config.Relations{MaxPerUser: tc.configured}}
		if s := NewRelationsService(nil, env); s.MaxPerUser != tc.want {
			t.Fatalf("service: configured %d, limit %d, want %d", tc.configured, s.MaxPerUser, tc.want)
		}

		if r := repo.NewRelationsRepo(nil, env); r.MaxPerUser != tc.want {
			t.Fatalf("repo: configured %d, limit %d, want %d", tc.configured, r.MaxPerUser, tc.want)
		}
	}
}

// openRelationsSchema opens a connection pool whose connections all use the given (new, empty) schema, with the
// relations shard tables created as at service start-up.
func openRelationsSchema(t *testing.T, schema string) *gorm.DB {
	t.Helper()

	dsn := os.Getenv("MOMENTS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("MOMENTS_TEST_PG_DSN not set")
	}

	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}

	for _, stmt := range []string{`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`, `CREATE SCHEMA ` + schema} {
		if err := admin.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	// search_path as a connection parameter, so that every connection of the pool uses the schema
	if strings.Contains(dsn, "://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}

		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}

		admin.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)

		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	if err := infra.SetupRelationsShards(db); err != nil {
		t.Fatal(err)
	}

	return db
}

func newPerUserService(db *gorm.DB, maxPerUser int) *RelationsService {
	env := config.Env{Relations: config.Relations{MaxItemsPerRequest: 100, MaxPerUser: maxPerUser}}
	return NewRelationsService(repo.NewRelationsRepo(&infra.MomentsClient{DB: db}, env), env)
}

func storedRelations(t *testing.T, db *gorm.DB, pubkey string) int64 {
	t.Helper()

	var n int64
	if err := db.Model(&modelGorm.Relation{}).Where("pubkey = ?", pubkey).Count(&n).Error; err != nil {
		t.Fatal(err)
	}

	return n
}

// laterItems returns the items with UpdatedAt one second later (an update the service applies)
func laterItems(items []req.RelationItem) []req.RelationItem {
	out := make([]req.RelationItem, len(items))
	for i, item := range items {
		out[i] = req.RelationItem{Pubkey: item.Pubkey, UpdatedAt: item.UpdatedAt + 1000}
	}

	return out
}

func TestReportRelationsMaxPerUserPG(t *testing.T) {
	db := openRelationsSchema(t, "relations_per_user_test")
	s := newPerUserService(db, 50)
	ctx := apicontext.New()
	me := relationsTestPubkey(t)

	report := func(method string, friends, blocks []req.RelationItem) error {
		return s.ReportRelations(ctx, me, req.ReportRelationsRequest{Method: method, FriendRelations: friends, BlockRelations: blocks})
	}

	first := relationItems(t, 30)
	if err := report("upsert", first, nil); err != nil {
		t.Fatalf("30 of 50: %v", err)
	}

	// 30 stored + 21 new > 50: refused as a whole, nothing of it stored
	if err := report("upsert", relationItems(t, 11), relationItems(t, 10)); !errors.Is(err, xerror.ErrRelationsTooManyItems) {
		t.Fatalf("51 of 50: err = %v, want ErrRelationsTooManyItems", err)
	}

	if n := storedRelations(t, db, me); n != 30 {
		t.Fatalf("stored %d after a refused report, want 30", n)
	}

	// Exactly up to the limit; the same pubkey as friend and as blocked is one row
	second := relationItems(t, 20)
	if err := report("upsert", second, second[:10]); err != nil {
		t.Fatalf("50 of 50: %v", err)
	}

	if n := storedRelations(t, db, me); n != 50 {
		t.Fatalf("stored %d, want 50", n)
	}

	// At the limit, updates of stored relations are accepted (friend and block lists, newer timestamps)
	if err := report("upsert", laterItems(first), laterItems(second[10:])); err != nil {
		t.Fatalf("update at the limit: %v", err)
	}

	// One new pubkey among updates is refused
	if err := report("upsert", append(laterItems(laterItems(first[:5])), relationItems(t, 1)...), nil); !errors.Is(err, xerror.ErrRelationsTooManyItems) {
		t.Fatalf("one new at the limit: err = %v, want ErrRelationsTooManyItems", err)
	}

	// Removing relations keeps their rows (they record the removal), so it frees nothing
	if err := report("delete", laterItems(laterItems(laterItems(first[:10]))), nil); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if n := storedRelations(t, db, me); n != 50 {
		t.Fatalf("stored %d after delete, want 50", n)
	}

	if err := report("upsert", relationItems(t, 1), nil); !errors.Is(err, xerror.ErrRelationsTooManyItems) {
		t.Fatalf("new after delete: err = %v, want ErrRelationsTooManyItems", err)
	}

	// Another user is not affected
	other := relationsTestPubkey(t)
	if err := s.ReportRelations(ctx, other, req.ReportRelationsRequest{Method: "upsert", FriendRelations: relationItems(t, 50)}); err != nil {
		t.Fatalf("other user: %v", err)
	}
}

// Concurrent reports of one user cannot together exceed the limit: the check and the writes of a report run under the
// user's lock.
func TestReportRelationsMaxPerUserConcurrentPG(t *testing.T) {
	db := openRelationsSchema(t, "relations_per_user_conc_test")
	s := newPerUserService(db, 50)
	me := relationsTestPubkey(t)

	const reports = 12 // 12 x 10 new pubkeys against a limit of 50

	var (
		wg               sync.WaitGroup
		mu               sync.Mutex
		accepted, refuse int
		unexpected       []error
	)

	start := make(chan struct{})

	for range reports {
		items := relationItems(t, 10)

		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start

			err := s.ReportRelations(apicontext.New(), me, req.ReportRelationsRequest{Method: "upsert", FriendRelations: items})

			mu.Lock()
			defer mu.Unlock()

			switch {
			case err == nil:
				accepted++
			case errors.Is(err, xerror.ErrRelationsTooManyItems):
				refuse++
			default:
				unexpected = append(unexpected, err)
			}
		}()
	}

	close(start)
	wg.Wait()

	if len(unexpected) > 0 {
		t.Fatalf("unexpected errors: %v", unexpected)
	}

	if n := storedRelations(t, db, me); n != 50 || accepted != 5 || refuse != reports-5 {
		t.Fatalf("stored %d relations, %d reports accepted, %d refused; want 50, 5, %d", n, accepted, refuse, reports-5)
	}
}

// A report that fails while writing stores nothing (friend and block items are written in one transaction)
func TestReportRelationsAtomicPG(t *testing.T) {
	db := openRelationsSchema(t, "relations_per_user_atomic_test")
	s := newPerUserService(db, 50)
	me := relationsTestPubkey(t)

	// A blocked pubkey longer than the column (char(64)) makes the block part fail after the friend part was written
	bad := []req.RelationItem{{Pubkey: relationsTestPubkey(t) + "00", UpdatedAt: time.Now().UnixMilli()}}

	err := s.ReportRelations(apicontext.New(), me, req.ReportRelationsRequest{Method: "upsert", FriendRelations: relationItems(t, 5), BlockRelations: bad})
	if !errors.Is(err, xerror.ErrRelationsProcessBlockFailed) {
		t.Fatalf("err = %v, want ErrRelationsProcessBlockFailed", err)
	}

	if n := storedRelations(t, db, me); n != 0 {
		t.Fatalf("stored %d relations of a failed report, want 0", n)
	}
}
