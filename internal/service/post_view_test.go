package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
)

// Tests of the post view-permission rule. The pubkeys are random placeholders.

var (
	pvAuthor  = "cb6b8e5a54521b4060c6a44c1fff721700bbd1f86118995bc745b3f4f4497800"
	pvVisitor = "814ff5185f4ad51666616f7ea4d4ff08654c4b4bc72cf34784fb53d0e0b2183a"
	pvNow     = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
)

type fakeRelations struct {
	rows  map[string]*modelGorm.Relation // key: pubkey + ">" + target
	err   error
	calls int
}

func (f *fakeRelations) FindRelation(_ *apicontext.ApiContext, pubkey, target string) (*modelGorm.Relation, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}

	return f.rows[pubkey+">"+target], nil
}

func (f *fakeRelations) set(from, to string, friend, block bool) {
	if f.rows == nil {
		f.rows = map[string]*modelGorm.Relation{}
	}

	f.rows[from+">"+to] = &modelGorm.Relation{Pubkey: from, TargetPubkey: to, IsFriend: friend, IsBlock: block}
}

type fakePrivacy struct {
	setting modelGorm.PrivacySetting
	calls   int
}

func (f *fakePrivacy) FetchPrivacySettings(_ *apicontext.ApiContext, pubkey string) (*modelGorm.PrivacySetting, error) {
	f.calls++
	s := f.setting
	s.Pubkey = pubkey

	return &s, nil
}

type fakeStrangerPosts struct {
	recent []modelGorm.Post
	calls  int
}

func (f *fakeStrangerPosts) GetStrangerPosts(_ *apicontext.ApiContext, _ string, _, _ int, _ bool) ([]modelGorm.Post, error) {
	f.calls++
	return f.recent, nil
}

func newTestPostView(mode string, rel *fakeRelations, pri *fakePrivacy, sp *fakeStrangerPosts) *PostViewService {
	return &PostViewService{
		mode:      mode,
		relations: rel,
		privacy:   pri,
		posts:     sp,
		now:       func() time.Time { return pvNow },
	}
}

func postAgedDays(id string, days int) *modelGorm.Post {
	return &modelGorm.Post{
		EventID:      id,
		AuthorPubkey: pvAuthor,
		PublishedAt:  pvNow.AddDate(0, 0, -days).UnixMilli(),
	}
}

func testCtx() *apicontext.ApiContext {
	return &apicontext.ApiContext{Context: context.Background()}
}

func TestGuardPostRules(t *testing.T) {
	mutual := func(r *fakeRelations) {
		r.set(pvAuthor, pvVisitor, true, false)
		r.set(pvVisitor, pvAuthor, true, false)
	}

	cases := []struct {
		name      string
		visitor   string
		relations func(r *fakeRelations)
		scopeDays int
		strangers bool
		recentIDs []string
		ageDays   int
		allowed   bool
	}{
		{name: "author sees own old post", visitor: pvAuthor, scopeDays: 3, ageDays: 400, allowed: true},
		{name: "mutual friend inside view scope", visitor: pvVisitor, relations: mutual, scopeDays: 3, ageDays: 2, allowed: true},
		{name: "mutual friend outside view scope", visitor: pvVisitor, relations: mutual, scopeDays: 3, ageDays: 10, allowed: false},
		{name: "mutual friend, scope unlimited", visitor: pvVisitor, relations: mutual, scopeDays: 0, ageDays: 1000, allowed: true},
		{
			name: "blocked by author", visitor: pvVisitor, scopeDays: 0, strangers: true, recentIDs: []string{"p"}, ageDays: 1,
			relations: func(r *fakeRelations) {
				r.set(pvAuthor, pvVisitor, true, true)
				r.set(pvVisitor, pvAuthor, true, false)
			},
			allowed: false,
		},
		{
			name: "one-way friend is a stranger (strangers off)", visitor: pvVisitor, scopeDays: 0, ageDays: 1,
			relations: func(r *fakeRelations) { r.set(pvAuthor, pvVisitor, true, false) },
			allowed:   false,
		},
		{name: "stranger, strangers off", visitor: pvVisitor, scopeDays: 0, ageDays: 1, allowed: false},
		{name: "stranger, post among recent ten", visitor: pvVisitor, strangers: true, recentIDs: []string{"x", "p"}, ageDays: 1, allowed: true},
		{name: "stranger, post not among recent ten", visitor: pvVisitor, strangers: true, recentIDs: []string{"x", "y"}, ageDays: 1, allowed: false},
		{name: "empty visitor", visitor: "", ageDays: 1, allowed: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel := &fakeRelations{}
			if tc.relations != nil {
				tc.relations(rel)
			}

			pri := &fakePrivacy{setting: modelGorm.PrivacySetting{DefaultFriendsViewScope: tc.scopeDays, StrangersCanViewLastTen: tc.strangers}}
			sp := &fakeStrangerPosts{}

			for _, id := range tc.recentIDs {
				sp.recent = append(sp.recent, modelGorm.Post{EventID: id})
			}

			post := postAgedDays("p", tc.ageDays)

			enforce := newTestPostView(config.PostViewModeEnforce, rel, pri, sp)
			err := enforce.GuardPost(testCtx(), post, tc.visitor, "detail")

			if tc.allowed && err != nil {
				t.Fatalf("enforce: want allowed, got %v", err)
			}

			if !tc.allowed && !errors.Is(err, xerror.ErrPostsEventNotFound) {
				t.Fatalf("enforce: want ErrPostsEventNotFound, got %v", err)
			}

			// shadow only logs, it never refuses
			shadow := newTestPostView(config.PostViewModeShadow, rel, pri, sp)
			if err := shadow.GuardPost(testCtx(), post, tc.visitor, "detail"); err != nil {
				t.Fatalf("shadow must not deny, got %v", err)
			}
		})
	}
}

func TestGuardPostOffDoesNothing(t *testing.T) {
	rel, pri, sp := &fakeRelations{}, &fakePrivacy{}, &fakeStrangerPosts{}
	off := newTestPostView(config.PostViewModeOff, rel, pri, sp)

	if err := off.GuardPost(testCtx(), postAgedDays("p", 1), pvVisitor, "detail"); err != nil {
		t.Fatalf("off must allow, got %v", err)
	}

	if rel.calls+pri.calls+sp.calls != 0 {
		t.Fatalf("off must not query, got %d relation / %d privacy / %d stranger calls", rel.calls, pri.calls, sp.calls)
	}

	var nilService *PostViewService
	if err := nilService.GuardPost(testCtx(), postAgedDays("p", 1), pvVisitor, "detail"); err != nil {
		t.Fatalf("nil service must allow, got %v", err)
	}
}

func TestGuardPostLookupError(t *testing.T) {
	rel := &fakeRelations{err: errors.New("db down")}

	enforce := newTestPostView(config.PostViewModeEnforce, rel, &fakePrivacy{}, &fakeStrangerPosts{})
	if err := enforce.GuardPost(testCtx(), postAgedDays("p", 1), pvVisitor, "interactions"); !errors.Is(err, xerror.ErrInternalServerError) {
		t.Fatalf("enforce: want ErrInternalServerError on lookup failure, got %v", err)
	}

	shadow := newTestPostView(config.PostViewModeShadow, rel, &fakePrivacy{}, &fakeStrangerPosts{})
	if err := shadow.GuardPost(testCtx(), postAgedDays("p", 1), pvVisitor, "interactions"); err != nil {
		t.Fatalf("shadow: lookup failure must not change the response, got %v", err)
	}
}

func TestWithinFriendsViewScope(t *testing.T) {
	start := pvNow.AddDate(0, 0, -30).UnixMilli()

	if !withinFriendsViewScope(start, 30, pvNow) {
		t.Fatal("post exactly at the scope start must be visible")
	}

	if withinFriendsViewScope(start-1, 30, pvNow) {
		t.Fatal("post 1 ms before the scope start must be hidden")
	}

	if !withinFriendsViewScope(0, 0, pvNow) {
		t.Fatal("scope 0 means unlimited")
	}
}
