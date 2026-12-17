package repo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Cursor paging of the interaction list, the friends feed and a user's posts, in both directions, over data spread across
// several time-sharded tables and with equal timestamps. Needs PostgreSQL: skipped when MOMENTS_TEST_PG_DSN is not set;
// creates and drops its own schema paging_test. Ids and pubkeys are random.

func randomHex(t *testing.T) string {
	t.Helper()

	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}

	return hex.EncodeToString(b)
}

func newPagingRepo(t *testing.T) *PostsRepo {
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

	const schema = "paging_test"

	for _, stmt := range []string{`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`, `CREATE SCHEMA ` + schema, `SET search_path TO ` + schema} {
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	t.Cleanup(func() {
		db.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
		_ = sqlDB.Close()
	})

	env := config.Env{TableSharding: config.TableSharding{Strategy: "dynamic", StartYear: 2024, StartMonth: 1, PeriodMonths: 6}}

	return &PostsRepo{db: db, tableRouter: infra.NewTableRouter(db, env), queryLimits: constant.GetQueryLimits()}
}

// pagingTimes returns n timestamps spread over the last ~240 days (several shard periods), oldest first; every fourth
// one repeats the previous timestamp.
func pagingTimes(n int) []int64 {
	start := time.Now().Add(-240 * 24 * time.Hour).UnixMilli()
	step := (240 * 24 * time.Hour / time.Duration(n+1)).Milliseconds()

	out := make([]int64, n)
	for i := range out {
		out[i] = start + int64(i)*step
		if i%4 == 3 {
			out[i] = out[i-1]
		}
	}

	return out
}

func TestInteractionPagingBothDirectionsPG(t *testing.T) {
	r := newPagingRepo(t)
	postID, author, other := randomHex(t), randomHex(t), randomHex(t)

	var all []modelGorm.PostInteraction

	for i, ts := range pagingTimes(130) {
		it := modelGorm.PostInteraction{
			EventID: randomHex(t), RootPostID: postID, AuthorPubkey: randomHex(t), RootPubkey: author,
			Type: constants.InteractionTypeLike, InteractedAt: ts,
		}
		if i%2 == 1 {
			it.Type = constants.InteractionTypeComment
		}

		all = append(all, it)
	}

	// noise: a deleted interaction and one of another post
	deletedAt := time.Now().UnixMilli()
	noise := []modelGorm.PostInteraction{
		{EventID: randomHex(t), RootPostID: postID, AuthorPubkey: other, RootPubkey: author, Type: constants.InteractionTypeLike, InteractedAt: all[10].InteractedAt, DeletedAt: &deletedAt},
		{EventID: randomHex(t), RootPostID: randomHex(t), AuthorPubkey: other, RootPubkey: author, Type: constants.InteractionTypeLike, InteractedAt: all[20].InteractedAt},
	}

	tables := map[string]bool{}

	for _, it := range append(slices.Clone(all), noise...) {
		if err := r.tableRouter.EnsureTableExists("post_interactions", it.InteractedAt); err != nil {
			t.Fatal(err)
		}

		table := r.tableRouter.GetTableName("post_interactions", it.InteractedAt)
		tables[table] = true

		if err := r.db.Table(table).Create(&it).Error; err != nil {
			t.Fatal(err)
		}
	}

	if len(tables) < 2 {
		t.Fatalf("test data must span several shard tables, got %v", tables)
	}

	sort.Slice(all, func(i, j int) bool { return interactionBefore(all[i], all[j]) })

	for _, typ := range []string{"", constants.InteractionTypeComment} {
		var want []string

		for _, it := range all {
			if typ == "" || it.Type == typ {
				want = append(want, it.EventID)
			}
		}

		for _, limit := range []int32{1, 7, 50} {
			walk := func(cursor, direction string) []string {
				var got []string

				for page := 0; page < 1000; page++ {
					res, err := r.GetPostInteractionsPaginated(context.Background(), postID, limit, cursor, direction, typ)
					if err != nil {
						t.Fatalf("type %q limit %d page %d: %v", typ, limit, page, err)
					}

					var ids []string
					for k := 1; k < len(res.Items); k++ {
						if !interactionBefore(res.Items[k-1], res.Items[k]) {
							t.Fatalf("type %q limit %d page %d not in ascending order", typ, limit, page)
						}
					}

					for _, it := range res.Items {
						ids = append(ids, it.EventID)
					}

					if direction == constants.DirectionForward {
						slices.Reverse(ids)
					}

					got = append(got, ids...)

					if !res.HasMore {
						return got
					}

					if len(ids) != int(limit) || res.NextCursor != ids[len(ids)-1] {
						t.Fatalf("type %q limit %d page %d: hasMore with %d items, cursor %q", typ, limit, page, len(ids), res.NextCursor)
					}

					cursor = res.NextCursor
					if direction == "" {
						direction = constants.DirectionNext
					}
				}

				t.Fatal("too many pages")

				return nil
			}

			if got := walk("", ""); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("type %q limit %d next: got %d items, want %d", typ, limit, len(got), len(want))
			}

			for _, from := range []int{len(want) - 1, len(want) / 2} {
				back := slices.Clone(want[:from])
				slices.Reverse(back)

				if got := walk(want[from], constants.DirectionForward); strings.Join(got, ",") != strings.Join(back, ",") {
					t.Fatalf("type %q limit %d forward from %d: got %d items, want %d", typ, limit, from, len(got), len(back))
				}
			}
		}
	}
}

func TestPostPagingBothDirectionsPG(t *testing.T) {
	r := newPagingRepo(t)
	authorA, authorB, viewer := randomHex(t), randomHex(t), randomHex(t)

	var all []modelGorm.Post

	for i, ts := range pagingTimes(90) {
		author := authorA
		if i%3 == 2 {
			author = authorB
		}

		all = append(all, modelGorm.Post{EventID: randomHex(t), AuthorPubkey: author, Content: "p", PublishedAt: ts})
	}

	tables := map[string]bool{}

	for _, p := range all {
		if err := r.tableRouter.EnsureTableExists("posts", p.PublishedAt); err != nil {
			t.Fatal(err)
		}

		table := r.tableRouter.GetTableName("posts", p.PublishedAt)
		tables[table] = true

		err := r.db.Exec(`INSERT INTO `+table+` (event_id, author_pubkey, content, published_at) VALUES (?, ?, ?, ?)`,
			p.EventID, p.AuthorPubkey, p.Content, p.PublishedAt).Error
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(tables) < 2 {
		t.Fatalf("test data must span several shard tables, got %v", tables)
	}

	sort.Slice(all, func(i, j int) bool { return postNewer(all[i], all[j]) }) // newest first

	ctx := &apicontext.ApiContext{Context: context.Background()}

	lists := []struct {
		name string
		want []string
		page func(limit int, cursor, direction string) ([]modelGorm.Post, error)
	}{
		{
			name: "user page",
			page: func(limit int, cursor, direction string) ([]modelGorm.Post, error) {
				return r.GetUserPosts(ctx, authorA, limit, cursor, direction, 0, false)
			},
		},
		{
			name: "friends feed",
			page: func(limit int, cursor, direction string) ([]modelGorm.Post, error) {
				return r.GetFriendsPosts(ctx, viewer, limit, cursor, direction, []string{authorA, authorB}, nil, false)
			},
		},
	}

	for _, p := range all {
		if p.AuthorPubkey == authorA {
			lists[0].want = append(lists[0].want, p.EventID)
		}

		lists[1].want = append(lists[1].want, p.EventID)
	}

	for _, list := range lists {
		for _, limit := range []int{1, 7, 25} {
			// walk reads pages until an empty one; every page must be newest first. The result is in walk order.
			walk := func(cursor, direction string) []string {
				var got []string

				for page := 0; page < 1000; page++ {
					posts, err := list.page(limit, cursor, direction)
					if err != nil {
						t.Fatalf("%s limit %d page %d: %v", list.name, limit, page, err)
					}

					if len(posts) == 0 {
						return got
					}

					if len(posts) > limit {
						t.Fatalf("%s limit %d page %d: %d posts", list.name, limit, page, len(posts))
					}

					ids := make([]string, 0, len(posts))
					for k, p := range posts {
						if k > 0 && !postNewer(posts[k-1], p) {
							t.Fatalf("%s limit %d page %d not newest first", list.name, limit, page)
						}

						ids = append(ids, p.EventID)
					}

					if direction == constants.DirectionForward {
						slices.Reverse(ids)
					}

					got = append(got, ids...)
					cursor = ids[len(ids)-1]

					if direction == "" {
						direction = constants.DirectionNext
					}
				}

				t.Fatal("too many pages")

				return nil
			}

			want := list.want
			if got := walk("", ""); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("%s limit %d next: got %d posts, want %d", list.name, limit, len(got), len(want))
			}

			// forward from the oldest and from a middle post walks up to the newest without gaps or repeats
			for _, from := range []int{len(want) - 1, len(want) / 2} {
				up := slices.Clone(want[:from])
				slices.Reverse(up)

				if got := walk(want[from], constants.DirectionForward); strings.Join(got, ",") != strings.Join(up, ",") {
					t.Fatalf("%s limit %d forward from %d: got %d posts, want %d", list.name, limit, from, len(got), len(up))
				}
			}
		}
	}
}
