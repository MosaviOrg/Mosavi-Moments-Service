package repo

import (
	"context"
	"fmt"
	"strings"

	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/lib/pq"
)

// Names of the post / interaction shard tables (including the unsharded base table). Used only to filter the result of
// the information_schema query.
const (
	postsTableRegex        = `^posts(_[0-9]{6})?$`
	interactionsTableRegex = `^post_interactions(_[0-9]{6})?$`
)

// listShardTables returns the tables of the current schema whose name matches regex.
func (r *PostsRepo) listShardTables(ctx context.Context, regex string) ([]string, error) {
	var names []string

	err := r.db.WithContext(ctx).Raw(
		`SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_name ~ ?`,
		regex,
	).Scan(&names).Error
	if err != nil {
		return nil, fmt.Errorf("list tables %s: %w", regex, err)
	}

	return names, nil
}

// likeEscape escapes the LIKE wildcards.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// FindAuthorMediaContaining returns the media lists of the author's own non-deleted posts (excluding excludePostID)
// and comments whose media_list text contains any of the needles. It is used after a post is deleted to decide
// whether the same file is still referenced. All shard tables are scanned; if any query fails an error is returned
// (the caller then gives up revoking, so that a file still in use is never revoked by mistake).
func (r *PostsRepo) FindAuthorMediaContaining(
	ctx context.Context, authorPubkey, excludePostID string, needles []string,
) ([]modelGorm.MediaList, error) {
	if len(needles) == 0 {
		return nil, nil
	}

	patterns := make([]string, 0, len(needles))
	for _, n := range needles {
		patterns = append(patterns, "%"+likeEscape(n)+"%")
	}

	var out []modelGorm.MediaList

	postTables, err := r.listShardTables(ctx, postsTableRegex)
	if err != nil {
		return nil, err
	}

	for _, t := range postTables {
		var rows []modelGorm.MediaList

		err := r.db.WithContext(ctx).Table(t).
			Where("author_pubkey = ? AND deleted_at IS NULL AND event_id <> ? AND media_list::text LIKE ANY (?)",
				authorPubkey, excludePostID, pq.Array(patterns)).
			Pluck("media_list", &rows).Error
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", t, err)
		}

		out = append(out, rows...)
	}

	interactionTables, err := r.listShardTables(ctx, interactionsTableRegex)
	if err != nil {
		return nil, err
	}

	for _, t := range interactionTables {
		var rows []modelGorm.MediaList

		err := r.db.WithContext(ctx).Table(t).
			Where("author_pubkey = ? AND deleted_at IS NULL AND media_list IS NOT NULL AND media_list::text LIKE ANY (?)",
				authorPubkey, pq.Array(patterns)).
			Pluck("media_list", &rows).Error
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", t, err)
		}

		out = append(out, rows...)
	}

	return out, nil
}
