package repo

import (
	"context"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

const (
	refAuthor = "152d12040f14acf8ff1ca5780c81ef2e0205f25bace494f9376f8d0c88e42ebc"
	refOther  = "dc34663e507c67620f88e58383191f71594a6d608b005b9bf7e5e0a0e6abe679"
)

// setupMediaRefFixture creates shard tables and rows in a dedicated schema.
// Needs PostgreSQL: skipped when MOMENTS_TEST_PG_DSN is not set.
// Example: MOMENTS_TEST_PG_DSN="host=127.0.0.1 port=5432 user=postgres dbname=postgres sslmode=disable"
func setupMediaRefFixture(t *testing.T) *gorm.DB {
	t.Helper()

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

	const schema = "revoke_ref_test"

	r := strings.NewReplacer("AUTHOR", refAuthor, "OTHER", refOther)
	stmts := []string{
		`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`,
		`CREATE SCHEMA ` + schema,
		`SET search_path TO ` + schema,
		`CREATE TABLE posts_202602 (event_id varchar(64), author_pubkey varchar(64), media_list jsonb, deleted_at bigint)`,
		`CREATE TABLE posts_202608 (event_id varchar(64), author_pubkey varchar(64), media_list jsonb, deleted_at bigint)`,
		`CREATE TABLE post_interactions_202608 (event_id varchar(64), author_pubkey varchar(64), media_list jsonb, deleted_at bigint)`,
		`CREATE TABLE posts_extra (event_id varchar(64), author_pubkey varchar(64), media_list jsonb, deleted_at bigint)`,
		r.Replace(`INSERT INTO posts_202602 VALUES
			('p1','AUTHOR','[{"type":1,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/h1.jpg"}]',NULL),
			('p2','AUTHOR','[{"type":1,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/h1.jpg"}]',123),
			('p3','OTHER','[{"type":1,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/h1.jpg"}]',NULL)`),
		r.Replace(`INSERT INTO posts_202608 VALUES
			('p4','AUTHOR','[{"type":2,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/v9.mp4","cover":"https://files.example.com/api/v1/download/AUTHOR/sig/h_2.jpg"}]',NULL),
			('p5','AUTHOR',NULL,NULL)`),
		r.Replace(`INSERT INTO post_interactions_202608 VALUES
			('c1','AUTHOR','[{"type":1,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/h3.jpg"}]',NULL),
			('c2','AUTHOR','[{"type":1,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/h4.jpg"}]',5)`),
		r.Replace(`INSERT INTO posts_extra VALUES ('x','AUTHOR','[{"type":1,"url":"https://files.example.com/api/v1/download/AUTHOR/sig/h4.jpg"}]',NULL)`),
	}
	for _, s := range stmts {
		err := db.Exec(s).Error
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}

	t.Cleanup(func() { db.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`) })

	return db
}

func TestFindAuthorMediaContaining(t *testing.T) {
	r := &PostsRepo{db: setupMediaRefFixture(t)}

	// p1 itself is excluded; p2 is deleted; p3 is someone else's post; the _ in h_2 is not a wildcard; comment c1
	// counts; c2 is deleted; posts_extra is not a shard table.
	got, err := r.FindAuthorMediaContaining(context.Background(), refAuthor, "p1", []string{"h1", "hx2", "h3", "h4"})
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0][0].URL != "https://files.example.com/api/v1/download/"+refAuthor+"/sig/h3.jpg" {
		t.Fatalf("unexpected %+v", got)
	}

	got, err = r.FindAuthorMediaContaining(context.Background(), refAuthor, "p0", []string{"h1", "h_2"})
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 {
		t.Fatalf("want p1 and p4, got %+v", got)
	}
}
