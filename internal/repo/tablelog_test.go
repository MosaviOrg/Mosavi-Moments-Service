package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"gorm.io/gorm"
)

func observeRepoLogs(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	t.Cleanup(log.ReplaceForTest(zap.New(core)))
	return logs
}

// Missing rows are not failures; real errors of one query make one ERROR line with the tables and the first error.
func TestTableFailuresOneLinePerQuery(t *testing.T) {
	logs := observeRepoLogs(t)

	var f tableFailures
	f.add("post_interactions_202602", nil)
	f.add("post_interactions_202608", gorm.ErrRecordNotFound)
	f.add("post_interactions_202702", fmt.Errorf("wrapped: %w", gorm.ErrRecordNotFound))
	f.log(3, "query interactions of post %s", "p1")
	if logs.Len() != 0 || f.count() != 0 || f.firstError() != nil {
		t.Fatalf("no failure expected, got %d entries, count %d", logs.Len(), f.count())
	}

	f.add("posts_202602", errors.New("connection reset by peer"))
	f.add("posts_202608", errors.New("timeout"))
	f.log(4, "query posts of user %s", "abcd...wxyz")
	entries := logs.All()
	if len(entries) != 1 || entries[0].Level != zapcore.ErrorLevel {
		t.Fatalf("want one ERROR line, got %+v", entries)
	}
	msg := entries[0].Message
	for _, want := range []string{"query posts of user abcd...wxyz", "2 of 4 tables failed", "posts_202602,posts_202608", "connection reset by peer"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	if f.count() != 2 || f.firstError() == nil {
		t.Errorf("count = %d, first = %v", f.count(), f.firstError())
	}
}

// A query canceled by its context (the client went away) is not a server fault.
func TestTableFailuresCanceledAtDebug(t *testing.T) {
	logs := observeRepoLogs(t)

	var f tableFailures
	f.add("posts_202602", fmt.Errorf("query: %w", context.Canceled))
	f.log(1, "query posts")
	entries := logs.All()
	if len(entries) != 1 || entries[0].Level != zapcore.DebugLevel {
		t.Fatalf("want one DEBUG line, got %+v", entries)
	}
}
