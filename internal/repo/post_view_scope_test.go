package repo

import (
	"os"
	"sort"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The friends feed is filtered by each author's "friends may see the last N days" setting. Pubkeys are placeholders.

func TestFriendsViewScopeConditionShape(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

	cond, args := friendsViewScopeCondition([]string{"me", "f3", "f0", "fx"}, map[string]int{"me": 0, "f3": 3, "f0": 0}, now)

	want := "(author_pubkey IN ? OR (author_pubkey IN ? AND published_at >= ?))"
	if cond != want {
		t.Fatalf("cond = %q, want %q", cond, want)
	}

	unlimited, ok := args[0].([]string)
	if !ok {
		t.Fatalf("args[0] = %#v", args[0])
	}

	sort.Strings(unlimited)

	// an author missing from friendCfgMap (fx) has no limit
	if len(unlimited) != 3 || unlimited[0] != "f0" || unlimited[1] != "fx" || unlimited[2] != "me" {
		t.Fatalf("unlimited group = %v", unlimited)
	}

	if g, ok := args[1].([]string); !ok || len(g) != 1 || g[0] != "f3" {
		t.Fatalf("3-day group = %#v", args[1])
	}

	if args[2] != now.AddDate(0, 0, -3).UnixMilli() {
		t.Fatalf("3-day start = %v", args[2])
	}

	if cond, args := friendsViewScopeCondition(nil, nil, now); cond != "1 = 0" || len(args) != 0 {
		t.Fatalf("empty friend list: %q %v", cond, args)
	}
}

// Needs PostgreSQL: skipped when MOMENTS_TEST_PG_DSN is not set.
func TestFriendsViewScopeConditionSQL(t *testing.T) {
	dsn := os.Getenv("MOMENTS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("MOMENTS_TEST_PG_DSN not set")
	}

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}

	sqlDB.SetMaxOpenConns(1) // SET search_path only applies to the current connection

	const schema = "post_view_scope_test"

	now := time.Now()
	day := int64(24 * time.Hour / time.Millisecond)
	nowMs := now.UnixMilli()

	stmts := []string{
		`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`,
		`CREATE SCHEMA ` + schema,
		`SET search_path TO ` + schema,
		`CREATE TABLE posts_t (event_id varchar(64), author_pubkey varchar(64), published_at bigint, deleted_at bigint)`,
	}
	for _, s := range stmts {
		if err := db.Exec(s).Error; err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}

	t.Cleanup(func() { db.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`) })

	rows := []struct {
		id, author string
		ageDays    int64
	}{
		{"me-old", "me", 400}, // the visitor: no limit
		{"f0-old", "f0", 400}, // author set no limit
		{"f3-new", "f3", 1},   // within 3 days
		{"f3-old", "f3", 10},  // older than 3 days
		{"f30-new", "f30", 20},
		{"f30-old", "f30", 40},
		{"other", "zz", 1}, // not in the friend list
	}
	for _, r := range rows {
		if err := db.Exec(`INSERT INTO posts_t VALUES (?, ?, ?, NULL)`, r.id, r.author, nowMs-r.ageDays*day).Error; err != nil {
			t.Fatal(err)
		}
	}

	cond, args := friendsViewScopeCondition(
		[]string{"me", "f0", "f3", "f30"},
		map[string]int{"me": 0, "f0": 0, "f3": 3, "f30": 30},
		now,
	)

	var got []string
	// the same combination as the per-table query of GetFriendsPosts: deleted_at, cursor time, author condition
	query := db.Table("posts_t").Where("deleted_at IS NULL").Where("published_at < ?", nowMs+1).Where(cond, args...)
	if err := query.Order("event_id").Pluck("event_id", &got).Error; err != nil {
		t.Fatal(err)
	}

	want := []string{"f0-old", "f3-new", "f30-new", "me-old"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
