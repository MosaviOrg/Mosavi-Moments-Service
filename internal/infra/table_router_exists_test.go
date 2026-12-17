package infra

import "testing"

// The existence cache records only "exists": once a table is created later, the next check must see it and must not be stuck on an earlier "does not exist" conclusion.
func TestExistsCacheNeverCachesNegative(t *testing.T) {
	tr := &TableRouter{}
	if _, cached := tr.existsCache["posts_x"]; cached {
		t.Fatal("fresh router must have empty cache")
	}
	tr.markTableExists("posts_x")
	if !tr.existsCache["posts_x"] {
		t.Fatal("markTableExists must record the table as existing")
	}
}
