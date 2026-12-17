package infra

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
)

// A table that does not hold the row is not a failure; real errors of one query make one ERROR line.
func TestShardFailuresOneLinePerQuery(t *testing.T) {
	logs := observeLogs(t, zapcore.DebugLevel)

	var f shardFailures
	f.add("posts_a", gorm.ErrRecordNotFound)
	f.add("posts_b", fmt.Errorf("wrapped: %w", gorm.ErrRecordNotFound))
	f.add("posts_c", nil)
	f.log("cross-shard query", 3)
	if logs.Len() != 0 {
		t.Fatalf("record not found logged: %+v", logs.All())
	}

	f.add("posts_d", errors.New("connection reset"))
	f.add("posts_e", errors.New("timeout"))
	f.log("cross-shard query", 5)
	entries := logs.All()
	if len(entries) != 1 || entries[0].Level != zapcore.ErrorLevel {
		t.Fatalf("want one ERROR line, got %+v", entries)
	}
	msg := entries[0].Message
	for _, want := range []string{"2 of 5 tables failed", "posts_d,posts_e", "connection reset"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}
