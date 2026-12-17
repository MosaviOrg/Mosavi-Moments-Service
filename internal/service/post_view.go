package service

import (
	"fmt"
	"time"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/log"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/logmask"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/repo"
)

// View permission of posts.
//
// Post detail, the interaction list of a post and creating a like / comment / reply use the same rule as a user's profile
// page (GetUserSquarePosts):
//   - the author: visible
//   - the author has blocked the visitor: not visible
//   - mutual friends: visible when published within the author's "friends may see the last N days" setting (0 = no limit)
//   - anyone else (strangers): visible only when the author lets strangers see the last ten posts and the post is one of
//     them (also limited by the days setting)
//
// The friends feed (GetFriendsPosts) only contains posts of mutual friends and is filtered by each author's days setting.
// Per-post visibility is not supported: new posts are only accepted with an empty or public visibility and are stored as
// public. Rows stored by earlier builds may still carry another scope; it is not enforced, and in shadow mode such rows
// are logged.
//
// Modes are described at config.PostView: off does nothing; shadow keeps responses unchanged and logs what would be
// refused; enforce (default) answers a post the visitor may not see like a missing post.

const (
	// strangerRecentPostCount is the number of recent posts strangers may see (same as GetStrangerPosts on the profile page).
	strangerRecentPostCount = 10

	postViewDenyBlocked       = "blocked_by_author"
	postViewDenyOutsideScope  = "outside_friends_view_scope"
	postViewDenyStranger      = "stranger_not_allowed"
	postViewDenyStrangerOlder = "stranger_outside_recent_ten"
	postViewDenyNoVisitor     = "no_visitor"
)

type postViewRelationFinder interface {
	FindRelation(ctx *apicontext.ApiContext, pubkey, targetPubkey string) (*modelGorm.Relation, error)
}

type postViewPrivacyFetcher interface {
	FetchPrivacySettings(ctx *apicontext.ApiContext, pubkey string) (*modelGorm.PrivacySetting, error)
}

type postViewStrangerPosts interface {
	GetStrangerPosts(ctx *apicontext.ApiContext, targetPubkey string, countLimit, viewScopeDays int, isMediaNotEmpty bool) ([]modelGorm.Post, error)
}

type PostViewService struct {
	mode      string
	relations postViewRelationFinder
	privacy   postViewPrivacyFetcher
	posts     postViewStrangerPosts
	now       func() time.Time
}

func NewPostViewService(env config.Env, relationsRepo *repo.RelationsRepo, privacyRepo *repo.PrivacyRepo, postsRepo *repo.PostsRepo) *PostViewService {
	mode := env.PostView.EffectiveMode()
	log.Infof("[post-view] mode=%s", mode)

	return &PostViewService{
		mode:      mode,
		relations: relationsRepo,
		privacy:   privacyRepo,
		posts:     postsRepo,
		now:       time.Now,
	}
}

// Enforce reports whether posts are actually refused / filtered.
func (s *PostViewService) Enforce() bool {
	return s != nil && s.mode == config.PostViewModeEnforce
}

// Shadow reports whether refusals are only logged.
func (s *PostViewService) Shadow() bool {
	return s != nil && s.mode == config.PostViewModeShadow
}

// GuardPost decides whether the visitor may see post. surface is only used in logs (detail / interactions /
// interaction-create / reply-create).
// In enforce mode a post the visitor may not see returns ErrPostsEventNotFound (the same answer as a missing post, so
// the existence of the post is not revealed); in shadow mode the decision is only logged and nil is returned; in off
// mode nothing is queried.
func (s *PostViewService) GuardPost(ctx *apicontext.ApiContext, post *modelGorm.Post, visitorPubkey, surface string) error {
	if s == nil || post == nil || (!s.Enforce() && !s.Shadow()) {
		return nil
	}

	if s.Shadow() && !isDefaultPostVisibility(post.Visibility) {
		log.Infof("[post-view] shadow: post %s on %s has visibility scope %q (not enforced)", post.EventID, surface, post.Visibility.Scope)
	}

	allowed, reason, err := s.canView(ctx, post, visitorPubkey)
	if err != nil {
		if s.Enforce() {
			// Logged once with the cause by response.Error
			return xerror.Wrap(xerror.ErrInternalServerError, fmt.Errorf("post-view check of post %s on %s for %s: %w",
				post.EventID, surface, logmask.Pubkey(visitorPubkey), err))
		}

		log.Warnf("[post-view] shadow: check failed for post %s on %s: %v", post.EventID, surface, err)

		return nil
	}

	if allowed {
		return nil
	}

	if s.Enforce() {
		log.Infof("[post-view] denied post %s on %s for visitor %s: %s", post.EventID, surface, logmask.Pubkey(visitorPubkey), reason)
		return xerror.ErrPostsEventNotFound
	}

	log.Infof("[post-view] shadow: would deny post %s on %s for visitor %s: %s", post.EventID, surface, logmask.Pubkey(visitorPubkey), reason)

	return nil
}

// canView collects the relations and privacy settings and decides.
func (s *PostViewService) canView(ctx *apicontext.ApiContext, post *modelGorm.Post, visitorPubkey string) (bool, string, error) {
	author := post.AuthorPubkey
	if visitorPubkey != "" && visitorPubkey == author {
		return true, "", nil
	}

	if visitorPubkey == "" {
		return false, postViewDenyNoVisitor, nil
	}

	fromAuthor, err := s.relations.FindRelation(ctx, author, visitorPubkey)
	if err != nil {
		return false, "", err
	}

	if fromAuthor != nil && fromAuthor.IsBlock {
		return false, postViewDenyBlocked, nil
	}

	privacy, err := s.privacy.FetchPrivacySettings(ctx, author)
	if err != nil {
		return false, "", err
	}

	mutual := false
	if relationGrantsFriendAccess(fromAuthor) {
		fromVisitor, err := s.relations.FindRelation(ctx, visitorPubkey, author)
		if err != nil {
			return false, "", err
		}

		mutual = relationGrantsFriendAccess(fromVisitor)
	}

	if mutual {
		if withinFriendsViewScope(post.PublishedAt, privacy.DefaultFriendsViewScope, s.now()) {
			return true, "", nil
		}

		return false, postViewDenyOutsideScope, nil
	}

	if !privacy.StrangersCanViewLastTen {
		return false, postViewDenyStranger, nil
	}

	recent, err := s.posts.GetStrangerPosts(ctx, author, strangerRecentPostCount, privacy.DefaultFriendsViewScope, false)
	if err != nil {
		return false, "", err
	}

	for _, p := range recent {
		if p.EventID == post.EventID {
			return true, "", nil
		}
	}

	return false, postViewDenyStrangerOlder, nil
}

// ShadowFeed, in shadow mode, counts the posts of a feed page that are outside their author's days setting (and would be
// filtered in enforce mode) and logs the count.
func (s *PostViewService) ShadowFeed(visitorPubkey string, posts []modelGorm.Post, friendCfgMap map[string]int) {
	if !s.Shadow() || len(posts) == 0 {
		return
	}

	now := s.now()
	hidden := 0
	nonDefault := 0

	for _, p := range posts {
		if p.AuthorPubkey != visitorPubkey && !withinFriendsViewScope(p.PublishedAt, friendCfgMap[p.AuthorPubkey], now) {
			hidden++
		}

		if !isDefaultPostVisibility(p.Visibility) {
			nonDefault++
		}
	}

	if hidden > 0 {
		log.Infof("[post-view] shadow: feed would hide %d of %d posts for visitor %s (outside friends view scope)", hidden, len(posts), logmask.Pubkey(visitorPubkey))
	}

	if nonDefault > 0 {
		log.Infof("[post-view] shadow: feed page has %d posts with a non-public visibility scope (not enforced)", nonDefault)
	}
}

// relationGrantsFriendAccess matches SquareService.hasFriendAccess: is_friend and not blocked.
func relationGrantsFriendAccess(r *modelGorm.Relation) bool {
	return r != nil && r.IsFriend && !r.IsBlock
}

// withinFriendsViewScope: days <= 0 means no limit; otherwise the post must not be older than days days before now
// (the same start as GetUserPosts).
func withinFriendsViewScope(publishedAtMs int64, days int, now time.Time) bool {
	if days <= 0 {
		return true
	}

	return publishedAtMs >= now.AddDate(0, 0, -days).UnixMilli()
}

// isDefaultPostVisibility: not set, or public.
func isDefaultPostVisibility(v modelGorm.PostVisibility) bool {
	return v.Scope == "" || v.Scope == constants.VisibilityScopePublic
}
