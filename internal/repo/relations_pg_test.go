package repo

import (
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// The mutual-friend list is computed with one SQL statement that reads at most Relations.MaxPerUser friend relations
// of the user. Needs PostgreSQL: skipped when MOMENTS_TEST_PG_DSN is not set; creates and drops its own schema
// relations_pg_test. Pubkeys are random.

func newRelationsPGRepo(t *testing.T) (*RelationsRepo, *int) {
	t.Helper()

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

	const schema = "relations_pg_test"

	for _, stmt := range []string{`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`, `CREATE SCHEMA ` + schema, `SET search_path TO ` + schema} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	t.Cleanup(func() {
		db.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
		_ = sqlDB.Close()
	})

	// The same sharding set-up as the service
	if err := infra.SetupRelationsShards(db); err != nil {
		t.Fatal(err)
	}

	// Count the statements that read rows: Find / First / Pluck run the query callbacks, Raw(...).Scan the row callbacks
	queries := 0
	count := func(*gorm.DB) { queries++ }
	if err := db.Callback().Query().After("gorm:query").Register("test:count_queries", count); err != nil {
		t.Fatal(err)
	}

	if err := db.Callback().Row().After("gorm:row").Register("test:count_rows", count); err != nil {
		t.Fatal(err)
	}

	return &RelationsRepo{Client: &infra.MomentsClient{DB: db}}, &queries
}

// putRelation stores the relation from -> to through the repository (deleted = soft-deleted afterwards)
func putRelation(t *testing.T, r *RelationsRepo, from, to string, friend, block, deleted bool) {
	t.Helper()

	ctx := apicontext.New()
	now := time.Now()

	rel := &modelGorm.Relation{Pubkey: from, TargetPubkey: to, IsFriend: friend, IsBlock: block, UpdatedAt: now}
	if err := r.UpsertRelation(ctx, rel); err != nil {
		t.Fatal(err)
	}

	if deleted {
		table, _ := infra.RelationsShardTable(from)
		if err := r.Client.DB.Exec(`UPDATE `+table+` SET deleted_at = ? WHERE pubkey = ? AND target_pubkey = ?`, now, from, to).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func friendKeys(rels []modelGorm.Relation) []string {
	keys := make([]string, 0, len(rels))
	for _, rel := range rels {
		keys = append(keys, rel.TargetPubkey)
	}

	return keys
}

func TestGetFriendsListOneStatementPG(t *testing.T) {
	r, queries := newRelationsPGRepo(t)
	ctx := apicontext.New()
	me := randomHex(t)

	// 200 reported friends spread over the shards: every fifth one is mutual, the others are not for various reasons
	var want []string

	for i := range 200 {
		friend := randomHex(t)
		if i%50 == 10 {
			friend = strings.ToUpper(friend) // upper-case hex: its rows live in the shard of the lower-case character
		}

		putRelation(t, r, me, friend, true, false, false)

		switch i % 5 {
		case 0: // mutual
			putRelation(t, r, friend, me, true, false, false)
			want = append(want, friend)
		case 1: // the friend blocked me
			putRelation(t, r, friend, me, true, true, false)
		case 2: // the friend's relation is deleted
			putRelation(t, r, friend, me, true, false, true)
		case 3: // the friend does not list me as a friend
			putRelation(t, r, friend, me, false, false, false)
		case 4: // no reverse row at all
		}
	}

	// Not friends either: a mutual relation I block myself, a mutual relation I deleted, a pubkey that lists me as a
	// friend that I do not list
	blocked := randomHex(t)
	putRelation(t, r, me, blocked, true, true, false)
	putRelation(t, r, blocked, me, true, false, false)

	removed := randomHex(t)
	putRelation(t, r, me, removed, true, false, true)
	putRelation(t, r, removed, me, true, false, false)

	putRelation(t, r, randomHex(t), me, true, false, false)

	sort.Strings(want) // the list is ordered by target pubkey

	*queries = 0
	got, total, err := r.GetFriendsList(ctx, me, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	gotKeys := friendKeys(got)
	if total != int64(len(want)) || len(gotKeys) != len(want) {
		t.Fatalf("got %d friends (total %d), want %d", len(gotKeys), total, len(want))
	}

	for i := range want {
		if gotKeys[i] != want[i] {
			t.Fatalf("friend list differs at %d", i)
		}
	}

	// One statement, whatever the length of the list (before: one query for my relations plus reverse lookups)
	if *queries != 1 {
		t.Fatalf("GetFriendsList ran %d statements for %d reported friends, want 1", *queries, 203)
	}

	// Paged variant: the same order and total
	page, total, err := r.GetFriendsList(ctx, me, 10, 15)
	if err != nil {
		t.Fatal(err)
	}

	if total != int64(len(want)) || len(page) != 15 || page[0].TargetPubkey != want[10] {
		t.Fatalf("paged: %d items, total %d", len(page), total)
	}

	if page, total, err := r.GetFriendsList(ctx, me, len(want), 15); err != nil || len(page) != 0 || total != int64(len(want)) {
		t.Fatalf("page past the end: %d items, total %d, err %v", len(page), total, err)
	}
}

// The list reads at most MaxPerUser friend relations of the user (those with the smallest target pubkeys), so a user
// with more relations than the limit (stored before the limit, or after lowering it) costs no more than the limit.
func TestGetFriendsListBoundedByMaxPerUserPG(t *testing.T) {
	r, _ := newRelationsPGRepo(t)
	ctx := apicontext.New()
	me := randomHex(t)

	var mutual []string

	for range 40 {
		friend := randomHex(t)
		putRelation(t, r, me, friend, true, false, false)
		putRelation(t, r, friend, me, true, false, false)
		mutual = append(mutual, friend)
	}

	sort.Strings(mutual)

	r.MaxPerUser = 25

	got, total, err := r.GetFriendsList(ctx, me, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	if total != 25 || len(got) != 25 {
		t.Fatalf("got %d friends (total %d), want the first 25", len(got), total)
	}

	for i, key := range friendKeys(got) {
		if key != mutual[i] {
			t.Fatalf("friend %d is not the %d-th smallest pubkey", i, i)
		}
	}

	// Relations that are not friends are not part of the limit: the 25 friend relations read are the 25 smallest
	// friend targets, whatever non-friend rows sort before them
	for range 30 {
		putRelation(t, r, me, "0"+randomHex(t)[1:], false, true, false) // blocked only, smallest pubkeys
	}

	got, _, err = r.GetFriendsList(ctx, me, 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	if keys := friendKeys(got); len(keys) != 25 || keys[0] != mutual[0] || keys[24] != mutual[24] {
		t.Fatalf("with non-friend rows: got %d friends", len(keys))
	}
}

// Pubkeys that map to no shard: an unknown first character of the user's own pubkey gives an empty list (no rows can be
// stored for it), and targets that map to no shard (the report path does not validate them) are never mutual.
func TestGetFriendsListUnshardablePubkeysPG(t *testing.T) {
	r, _ := newRelationsPGRepo(t)
	ctx := apicontext.New()
	me := randomHex(t)

	putRelation(t, r, me, "-"+me[1:], true, false, false)
	putRelation(t, r, me, "é"+me[2:], true, false, false)

	got, total, err := r.GetFriendsList(ctx, me, 0, 0)
	if err != nil || len(got) != 0 || total != 0 {
		t.Fatalf("got %d relations (total %d, err %v), want none", len(got), total, err)
	}

	got, total, err = r.GetFriendsList(ctx, "-"+me[1:], 0, 0)
	if err != nil || len(got) != 0 || total != 0 {
		t.Fatalf("unshardable user: got %d relations (total %d, err %v), want none", len(got), total, err)
	}
}
