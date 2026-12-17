package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/constants"
	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/req"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/res"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/xerror"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/pkg/apicontext"
	"gorm.io/gorm"
)

// Tests of the view permission of the interaction list and of creating likes / comments / replies. The author and the
// visitor are pvAuthor / pvVisitor (post_view_test.go); the pubkeys and event ids are random placeholders.

var (
	ivFriend   = "98e37a0d22aaa0f3eafc0ad795b63e072580bef8888d872b52a1e0ba0ac3248e" // mutual friend of the author and the visitor
	ivOther    = "0bd8df7a00f597b537670e3bdbf7f5de0e296b1045f6f1c9c283bd47bc7986bc" // mutual friend of the author only
	ivStranger = "3ef9502fc94a8121e91fadb72619803b11867dd638f903d3f892dd0fccb8e2f7" // nobody's friend
)

const (
	ivPostID       = "a1a441658d7cb5fea359c896179303971fd561e1137c5952b8009276d42039dc"
	ivNewLikeID    = "6cb90280756f7c210731b734a120e3ceda35623a71e1deb812407eb43d656602"
	ivNewReplyID   = "b85ff97438dab83ffb47f332f6bf03fed3d0178f443ce9451eeea19300a1c138"
	ivGoneParentID = "5a4a9036dbccf0d95f6f49651997a34de12883e990bcf6ab88c87f98591a7888"
)

// fakeInteractionStore serves one post and its interactions (newest first). Methods a test does not expect are not
// implemented (the embedded nil interface panics).
type fakeInteractionStore struct {
	interactionsPostsStore

	post         *modelGorm.Post
	interactions []modelGorm.PostInteraction
	existing     map[string]*modelGorm.PostInteraction // events that were already stored (idempotent replay)
}

func (f *fakeInteractionStore) GetPostByID(_ context.Context, postID string) (*modelGorm.Post, error) {
	if f.post == nil || f.post.EventID != postID {
		return nil, gorm.ErrRecordNotFound
	}

	p := *f.post

	return &p, nil
}

// GetPostInteractionsPaginated follows the repo contract: f.interactions is in ascending order; the page holds the limit
// interactions nearest the cursor (after it for next, before it for forward) in ascending order; NextCursor is the one
// farthest from the cursor; HasMore tells whether more follow in that direction.
func (f *fakeInteractionStore) GetPostInteractionsPaginated(_ context.Context, _ string, limit int32, cursor string, direction string, interactionType string) (*modelGorm.PaginatedInteractionsResult, error) {
	backward := direction == constants.DirectionForward

	at := -1
	if backward {
		at = len(f.interactions)
	}

	if cursor != "" {
		at = slices.IndexFunc(f.interactions, func(it modelGorm.PostInteraction) bool { return it.EventID == cursor })
		if at < 0 {
			return nil, errors.New("cursor not found")
		}
	}

	var walk []modelGorm.PostInteraction

	for k := 1; ; k++ {
		i := at + k
		if backward {
			i = at - k
		}

		if i < 0 || i >= len(f.interactions) || len(walk) > int(limit) {
			break
		}

		if interactionType == "" || f.interactions[i].Type == interactionType {
			walk = append(walk, f.interactions[i])
		}
	}

	out := &modelGorm.PaginatedInteractionsResult{Items: []modelGorm.PostInteraction{}, HasMore: len(walk) > int(limit)}
	if out.HasMore {
		walk = walk[:limit]
	}

	if len(walk) > 0 {
		out.NextCursor = walk[len(walk)-1].EventID
	}

	if backward {
		slices.Reverse(walk)
	}

	out.Items = append(out.Items, walk...)

	return out, nil
}

func (f *fakeInteractionStore) GetInteractionsByEventIDs(_ context.Context, ids []string) ([]modelGorm.PostInteraction, error) {
	var out []modelGorm.PostInteraction

	for _, it := range f.interactions {
		for _, id := range ids {
			if it.EventID == id {
				out = append(out, it)
				break
			}
		}
	}

	return out, nil
}

func (f *fakeInteractionStore) GetInteractionByID(_ context.Context, id string) (*modelGorm.PostInteraction, error) {
	for i := range f.interactions {
		if f.interactions[i].EventID == id {
			it := f.interactions[i]
			return &it, nil
		}
	}

	return nil, gorm.ErrRecordNotFound
}

func (f *fakeInteractionStore) CheckEventExistsByKind(_ context.Context, eventID string, _ int) (bool, error) {
	_, ok := f.existing[eventID]
	return ok, nil
}

func (f *fakeInteractionStore) GetInteractionByIDIncludeDeleted(_ context.Context, eventID string) (*modelGorm.PostInteraction, error) {
	if it, ok := f.existing[eventID]; ok {
		return it, nil
	}

	return nil, gorm.ErrRecordNotFound
}

// fakeInteractionRelations answers InteractionCheck and the mutual friend list from one set of mutual friendships.
type fakeInteractionRelations struct {
	mutual       map[string]bool // key: a + ">" + b, set in both directions
	checks       int
	friendsCalls int
	friendsErr   error
}

func (f *fakeInteractionRelations) befriend(a, b string) {
	if f.mutual == nil {
		f.mutual = map[string]bool{}
	}

	f.mutual[a+">"+b] = true
	f.mutual[b+">"+a] = true
}

func (f *fakeInteractionRelations) InteractionCheck(_ *apicontext.ApiContext, pubkey, authorPubkey string) (bool, error) {
	f.checks++
	return pubkey == authorPubkey || f.mutual[pubkey+">"+authorPubkey], nil
}

func (f *fakeInteractionRelations) GetFriendsList(_ *apicontext.ApiContext, pubkey string, _, _ int) ([]req.FriendLiteItem, int64, error) {
	f.friendsCalls++
	if f.friendsErr != nil {
		return nil, 0, f.friendsErr
	}

	var out []req.FriendLiteItem

	for key := range f.mutual {
		if target, ok := strings.CutPrefix(key, pubkey+">"); ok {
			out = append(out, req.FriendLiteItem{Pubkey: target})
		}
	}

	return out, int64(len(out)), nil
}

func ivLike(id, author string) modelGorm.PostInteraction {
	return modelGorm.PostInteraction{EventID: id, RootPostID: ivPostID, AuthorPubkey: author, Type: constants.InteractionTypeLike}
}

func ivComment(id, author, parent string) modelGorm.PostInteraction {
	content := "text of " + id
	it := modelGorm.PostInteraction{EventID: id, RootPostID: ivPostID, AuthorPubkey: author, Type: constants.InteractionTypeComment, Content: &content}
	if parent != "" {
		it.ParentEventID = &parent
	}

	return it
}

// ivFixture: the author's post with likes and comments by the visitor, a mutual friend of both, and a friend of the
// author only.
func ivFixture(mode string, scopeDays, postAgeDays int) (*InteractionsService, *fakeInteractionStore, *fakeInteractionRelations) {
	store := &fakeInteractionStore{
		post: &modelGorm.Post{EventID: ivPostID, AuthorPubkey: pvAuthor, PublishedAt: pvNow.AddDate(0, 0, -postAgeDays).UnixMilli()},
		interactions: []modelGorm.PostInteraction{
			ivLike("like-friend", ivFriend),
			ivLike("like-other", ivOther),
			ivComment("comment-other", ivOther, ""),
			ivComment("comment-friend", ivFriend, ""),
			ivComment("reply-friend-to-other", ivFriend, "comment-other"),
			ivComment("reply-visitor-to-friend", pvVisitor, "comment-friend"),
			ivLike("like-visitor", pvVisitor),
			ivComment("reply-friend-to-gone", ivFriend, ivGoneParentID),
		},
	}

	rel := &fakeInteractionRelations{}
	rel.befriend(pvAuthor, pvVisitor)
	rel.befriend(pvAuthor, ivFriend)
	rel.befriend(pvAuthor, ivOther)
	rel.befriend(pvVisitor, ivFriend)

	// the same relations for the post view check
	pvRel := &fakeRelations{}
	for key := range rel.mutual {
		from, to, _ := strings.Cut(key, ">")
		pvRel.set(from, to, true, false)
	}

	pri := &fakePrivacy{setting: modelGorm.PrivacySetting{DefaultFriendsViewScope: scopeDays}}

	svc := &InteractionsService{
		postsRepo:        store,
		relationsService: rel,
		postView:         newTestPostView(mode, pvRel, pri, &fakeStrangerPosts{}),
	}

	return svc, store, rel
}

func itemIDs(data *res.PostInteractionsPaginatedData) []string {
	var ids []string
	for _, it := range data.Items {
		ids = append(ids, it.EventID)
	}

	for _, it := range data.LikeList {
		ids = append(ids, it.LikeID)
	}

	for _, it := range data.ReplyList {
		ids = append(ids, it.ReplyID)
	}

	return ids
}

func TestInteractionListFollowsPostDetailFilter(t *testing.T) {
	all := []string{"like-friend", "like-other", "comment-other", "comment-friend", "reply-friend-to-other", "reply-visitor-to-friend", "like-visitor", "reply-friend-to-gone"}
	// off / shadow keep the old answer: only the reply to a comment by a non-friend is hidden
	old := []string{"like-friend", "like-other", "comment-other", "comment-friend", "reply-visitor-to-friend", "like-visitor", "reply-friend-to-gone"}

	cases := []struct {
		name    string
		mode    string
		visitor string
		typ     string
		want    []string
	}{
		{name: "enforce, visitor sees only friends", mode: config.PostViewModeEnforce, visitor: pvVisitor, want: []string{"like-friend", "comment-friend", "reply-visitor-to-friend", "like-visitor"}},
		{name: "enforce, likes only", mode: config.PostViewModeEnforce, visitor: pvVisitor, typ: constants.InteractionTypeLike, want: []string{"like-friend", "like-visitor"}},
		{name: "enforce, comments only", mode: config.PostViewModeEnforce, visitor: pvVisitor, typ: constants.InteractionTypeComment, want: []string{"comment-friend", "reply-visitor-to-friend"}},
		{name: "enforce, post author sees all", mode: config.PostViewModeEnforce, visitor: pvAuthor, want: all},
		{name: "shadow keeps the old answer", mode: config.PostViewModeShadow, visitor: pvVisitor, want: old},
		{name: "off keeps the old answer", mode: config.PostViewModeOff, visitor: pvVisitor, want: old},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := ivFixture(tc.mode, 0, 1)

			got, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, tc.visitor, 20, "", "", tc.typ)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if strings.Join(itemIDs(got), ",") != strings.Join(tc.want, ",") {
				t.Fatalf("items = %v, want %v", itemIDs(got), tc.want)
			}

			if got.HasMore || got.NextCursor != "" {
				t.Fatalf("hasMore = %t, nextCursor = %q, want false and empty", got.HasMore, got.NextCursor)
			}
		})
	}
}

func TestInteractionListNonFriendChecksOnce(t *testing.T) {
	// off: no post view check, so the relation check of the list itself is what answers
	svc, _, rel := ivFixture(config.PostViewModeOff, 0, 1)

	got, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, ivStranger, 20, "", "", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(itemIDs(got)) != 0 || got.HasMore || got.NextCursor != "" {
		t.Fatalf("non-friend must get an empty page, got %v hasMore=%t cursor=%q", itemIDs(got), got.HasMore, got.NextCursor)
	}

	if rel.checks != 1 {
		t.Fatalf("relation checks = %d, want 1 (not one per interaction)", rel.checks)
	}

	// enforce: a non-friend may not see the post at all
	svc, _, _ = ivFixture(config.PostViewModeEnforce, 0, 1)
	if _, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, ivStranger, 20, "", "", ""); !errors.Is(err, xerror.ErrPostsEventNotFound) {
		t.Fatalf("enforce non-friend: want ErrPostsEventNotFound, got %v", err)
	}
}

func TestInteractionListFriendListError(t *testing.T) {
	svc, _, rel := ivFixture(config.PostViewModeEnforce, 0, 1)
	rel.friendsErr = errors.New("db down")

	if _, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", ""); !errors.Is(err, xerror.ErrInternalServerError) {
		t.Fatalf("enforce: want ErrInternalServerError, got %v", err)
	}

	svc, _, rel = ivFixture(config.PostViewModeShadow, 0, 1)
	rel.friendsErr = errors.New("db down")

	got, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", "")
	if err != nil || len(itemIDs(got)) != 7 {
		t.Fatalf("shadow: friend list failure must not change the answer, got %v, %v", itemIDs(got), err)
	}

	svc, _, rel = ivFixture(config.PostViewModeOff, 0, 1)
	if _, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", ""); err != nil {
		t.Fatalf("off: unexpected error %v", err)
	}

	if rel.friendsCalls != 0 {
		t.Fatalf("off must not read the friend list, got %d calls", rel.friendsCalls)
	}
}

func ivLikeEvent() *req.NostrEvent {
	return &req.NostrEvent{ID: ivNewLikeID, Kind: 3003, Pubkey: pvVisitor, Tags: [][]string{{"e", ivPostID, "root"}}}
}

func ivReplyEvent() *req.NostrEvent {
	return &req.NostrEvent{
		ID: ivNewReplyID, Kind: 3002, Pubkey: pvVisitor, Content: "reply",
		Tags: [][]string{{"e", ivPostID, "root"}, {"e", "comment-friend", "reply"}},
	}
}

// The stored events make a request that passes every check end in the idempotent "already stored" answer, so no write
// path is needed.
func ivStoreExisting(store *fakeInteractionStore) {
	like := ivLike(ivNewLikeID, pvVisitor)
	reply := ivComment(ivNewReplyID, pvVisitor, "comment-friend")
	store.existing = map[string]*modelGorm.PostInteraction{ivNewLikeID: &like, ivNewReplyID: &reply}
}

func TestCreateInteractionChecksPostView(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		ageDays int
		denied  bool
	}{
		{name: "enforce, outside the author's days setting", mode: config.PostViewModeEnforce, ageDays: 10, denied: true},
		{name: "enforce, inside the author's days setting", mode: config.PostViewModeEnforce, ageDays: 1},
		{name: "shadow only logs", mode: config.PostViewModeShadow, ageDays: 10},
		{name: "off", mode: config.PostViewModeOff, ageDays: 10},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, _ := ivFixture(tc.mode, 3, tc.ageDays)
			ivStoreExisting(store)

			like, likeErr := svc.CreatePostInteraction(context.Background(), ivLikeEvent(), ivPostID, pvVisitor)
			reply, replyErr := svc.CreateReplyInteraction(context.Background(), ivReplyEvent(), ivPostID, "comment-friend", pvVisitor)

			if tc.denied {
				if !errors.Is(likeErr, xerror.ErrPostsEventNotFound) {
					t.Fatalf("like: want ErrPostsEventNotFound, got %v", likeErr)
				}

				if !errors.Is(replyErr, xerror.ErrPostsEventNotFound) {
					t.Fatalf("reply: want ErrPostsEventNotFound, got %v", replyErr)
				}

				return
			}

			if likeErr != nil || like.LikeId != ivNewLikeID {
				t.Fatalf("like: want success, got %+v, %v", like, likeErr)
			}

			if replyErr != nil || reply.ReplyId != ivNewReplyID {
				t.Fatalf("reply: want success, got %+v, %v", reply, replyErr)
			}
		})
	}
}

// ivWalkPages reads every page of the interaction list ("next" direction) and checks the paging contract: hasMore is
// true exactly when the next cursor is the last item of the page, and the last page is not empty.
func ivWalkPages(t *testing.T, svc *InteractionsService, visitor string, limit int32) []string {
	t.Helper()

	return ivWalk(t, svc, visitor, limit, "", "")
}

// ivWalk reads pages from cursor in direction until hasMore is false. Every page must be in ascending order; the result
// is in walk order (ascending for next, descending for forward). The paging contract checks of ivWalkPages apply.
func ivWalk(t *testing.T, svc *InteractionsService, visitor string, limit int32, cursor, direction string) []string {
	t.Helper()

	var all []string

	for page := 0; page < 1000; page++ {
		got, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, visitor, limit, cursor, direction, "")
		if err != nil {
			t.Fatalf("page %d: unexpected error %v", page, err)
		}

		ids := itemIDs(got)
		if !slices.IsSorted(ids) {
			t.Fatalf("page %d not in ascending order: %v", page, ids)
		}

		walked := slices.Clone(ids)
		if direction == constants.DirectionForward {
			slices.Reverse(walked)
		}

		all = append(all, walked...)

		if !got.HasMore {
			if got.NextCursor != "" {
				t.Fatalf("page %d: hasMore=false with cursor %q", page, got.NextCursor)
			}

			if len(ids) == 0 && page > 0 {
				t.Fatalf("page %d: empty last page after hasMore=true", page)
			}

			return all
		}

		if len(ids) != int(limit) || got.NextCursor != walked[len(walked)-1] {
			t.Fatalf("page %d: hasMore=true with %d items and cursor %q", page, len(ids), got.NextCursor)
		}

		cursor = got.NextCursor
		if direction == "" {
			direction = constants.DirectionNext
		}
	}

	t.Fatal("too many pages")

	return nil
}

func TestInteractionListPaging(t *testing.T) {
	// 30 interactions, all visible: limit 20 gives 20 + 10 in every mode
	for _, mode := range []string{config.PostViewModeOff, config.PostViewModeShadow, config.PostViewModeEnforce} {
		t.Run("30 visible, limit 20, "+mode, func(t *testing.T) {
			svc, store, _ := ivFixture(mode, 0, 1)
			store.interactions = nil

			var want []string

			for i := 0; i < 30; i++ {
				id := fmt.Sprintf("visible-%03d", i)
				store.interactions = append(store.interactions, ivLike(id, ivFriend))
				want = append(want, id)
			}

			first, err := svc.GetPostInteractionsPaginated(context.Background(), ivPostID, pvVisitor, 20, "", "", "")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if len(itemIDs(first)) != 20 || !first.HasMore || first.NextCursor != "visible-019" {
				t.Fatalf("first page: %d items, hasMore=%t, cursor=%q; want 20, true, visible-019", len(itemIDs(first)), first.HasMore, first.NextCursor)
			}

			if got := ivWalkPages(t, svc, pvVisitor, 20); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Fatalf("pages = %v, want %v", got, want)
			}
		})
	}

	// 125 interactions over three repo batches; in enforce every third one and the last five are by a non-friend of the
	// visitor and are skipped without leaving an empty last page
	for _, mode := range []string{config.PostViewModeOff, config.PostViewModeShadow, config.PostViewModeEnforce} {
		t.Run("hidden items across batches, "+mode, func(t *testing.T) {
			svc, store, _ := ivFixture(mode, 0, 1)
			store.interactions = nil

			var want []string

			for i := 0; i < 125; i++ {
				id := fmt.Sprintf("mixed-%03d", i)
				author := ivFriend
				if i%3 == 0 || i >= 120 {
					author = ivOther
				}

				it := ivLike(id, author)
				if i%2 == 1 {
					it = ivComment(id, author, "")
				}

				store.interactions = append(store.interactions, it)

				if author == ivFriend || mode != config.PostViewModeEnforce {
					want = append(want, id)
				}
			}

			for _, limit := range []int32{1, 7, 20, 50} {
				if got := ivWalkPages(t, svc, pvVisitor, limit); strings.Join(got, ",") != strings.Join(want, ",") {
					t.Fatalf("limit %d: got %d items, want %d: %v", limit, len(got), len(want), got)
				}

				// "forward" from the newest and from a middle item walks back to the oldest without gaps or repeats
				for _, from := range []int{len(want) - 1, len(want) / 2} {
					back := slices.Clone(want[:from])
					slices.Reverse(back)

					got := ivWalk(t, svc, pvVisitor, limit, want[from], constants.DirectionForward)
					if strings.Join(got, ",") != strings.Join(back, ",") {
						t.Fatalf("limit %d, forward from %s: got %d items, want %d: %v", limit, want[from], len(got), len(back), got)
					}
				}
			}
		})
	}
}
