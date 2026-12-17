package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// Logging of the interaction list: errors are logged once, loop failures once per call.

func observeInteractionLogs(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	t.Cleanup(log.ReplaceForTest(zap.New(core)))
	return logs
}

// failingParentRelations answers the check against the post author and fails every other check (the parents of replies).
type failingParentRelations struct {
	*fakeInteractionRelations
}

func (f failingParentRelations) InteractionCheck(ctx *apicontext.ApiContext, pubkey, authorPubkey string) (bool, error) {
	if authorPubkey == pvAuthor {
		return f.fakeInteractionRelations.InteractionCheck(ctx, pubkey, authorPubkey)
	}
	return false, errors.New("relations query timed out")
}

func TestInteractionListParentCheckFailuresLoggedOnce(t *testing.T) {
	svc, _, rel := ivFixture(config.PostViewModeOff, 0, 1)
	svc.relationsService = failingParentRelations{rel}
	logs := observeInteractionLogs(t)

	got, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, id := range itemIDs(got) {
		if id == "reply-friend-to-other" || id == "reply-visitor-to-friend" {
			t.Fatalf("a reply whose parent check failed was returned: %v", itemIDs(got))
		}
	}

	warns := logs.FilterLevelExact(zapcore.WarnLevel).All()
	if len(warns) != 1 {
		t.Fatalf("want one WARN for the failed parent checks, got %d: %+v", len(warns), warns)
	}
	if msg := warns[0].Message; !strings.Contains(msg, "parents of 2 replies") || !strings.Contains(msg, ivPostID) ||
		!strings.Contains(msg, "relations query timed out") || strings.Contains(msg, pvVisitor) {
		t.Fatalf("WARN message = %q", msg)
	}
}

// The enforce-mode friend list failure is returned with its cause, not logged here (response.Error logs it once).
func TestInteractionListFriendListErrorNotLoggedTwice(t *testing.T) {
	svc, _, rel := ivFixture(config.PostViewModeEnforce, 0, 1)
	rel.friendsErr = errors.New("db down")
	logs := observeInteractionLogs(t)

	_, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", "")
	if !errors.Is(err, xerror.ErrInternalServerError) || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("err = %v: want ErrInternalServerError carrying the cause", err)
	}
	if n := logs.FilterLevelExact(zapcore.ErrorLevel).Len() + logs.FilterLevelExact(zapcore.WarnLevel).Len(); n != 0 {
		t.Fatalf("the service logged the returned error: %+v", logs.All())
	}
}

// failingPostStore fails the post lookup with a database error.
type failingPostStore struct {
	*fakeInteractionStore
}

func (failingPostStore) GetPostByID(context.Context, string) (*modelGorm.Post, error) {
	return nil, errors.New("connection reset by peer")
}

// A missing post is a client outcome (no line); a database error answered like a missing post (unchanged code) is logged
// once at ERROR where it is converted.
func TestInteractionListPostLookupLevels(t *testing.T) {
	svc, _, _ := ivFixture(config.PostViewModeOff, 0, 1)
	logs := observeInteractionLogs(t)

	_, err := svc.GetPostInteractionsPaginated(context.Background(), "missing-post", pvVisitor, 20, "", "", "")
	if !errors.Is(err, xerror.ErrPostsEventNotFound) || logs.FilterLevelExact(zapcore.ErrorLevel).Len() != 0 {
		t.Fatalf("missing post: err=%v, errors logged=%d", err, logs.FilterLevelExact(zapcore.ErrorLevel).Len())
	}

	svc, store, _ := ivFixture(config.PostViewModeOff, 0, 1)
	svc.postsRepo = failingPostStore{store}
	_, err = svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", "")
	if !errors.Is(err, xerror.ErrPostsEventNotFound) {
		t.Fatalf("database error: the answer must stay ErrPostsEventNotFound, got %v", err)
	}
	errs := logs.FilterLevelExact(zapcore.ErrorLevel).All()
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "connection reset by peer") {
		t.Fatalf("database error: want one ERROR with the cause, got %+v", errs)
	}
}
