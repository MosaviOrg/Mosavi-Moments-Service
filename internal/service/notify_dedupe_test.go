package service

import (
	"testing"

	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/notification"
)

func postNotif(id string, deletedAt *int64) notification.ItemNotification {
	return notification.ItemNotification{
		Type:   "post",
		PostID: id,
		Post:   &notification.PostNotification{PostID: id, AuthorPubkey: "a", PublishedAt: 100, DeletedAt: deletedAt},
	}
}

// A deleted post keeps only its delete entry; its "post" entry is not re-pushed as a new post
func TestDeduplicateNotifications_DeletedPostOnlyDeleteEntry(t *testing.T) {
	s := &NotifyService{}
	del := int64(200)
	got := s.deduplicateNotifications([]notification.ItemNotification{
		postNotif("p1", nil),
		postNotif("p1", &del),
		postNotif("p2", nil),
		postNotif("p2", nil),
	})

	if len(got) != 2 {
		t.Fatalf("want 2 notifications, got %d", len(got))
	}

	if got[0].PostID != "p1" || got[0].Post.DeletedAt == nil {
		t.Fatalf("p1 should only keep the delete entry, got %+v", got[0].Post)
	}

	if got[1].PostID != "p2" || got[1].Post.DeletedAt != nil {
		t.Fatalf("p2 should keep one post entry, got %+v", got[1].Post)
	}
}

// With the delete entry first (different order) only the delete entry is kept as well
func TestDeduplicateNotifications_DeleteFirst(t *testing.T) {
	s := &NotifyService{}
	del := int64(200)
	got := s.deduplicateNotifications([]notification.ItemNotification{postNotif("p1", &del), postNotif("p1", nil)})

	if len(got) != 1 || got[0].Post.DeletedAt == nil {
		t.Fatalf("want only delete entry, got %d", len(got))
	}
}

// like / cancel_like behaviour is unchanged
func TestDeduplicateNotifications_LikeUnchanged(t *testing.T) {
	s := &NotifyService{}
	del := int64(300)
	like := func(d *int64) notification.ItemNotification {
		return notification.ItemNotification{Type: "like", PostID: "p1", Like: &notification.LikeNotification{LikeID: "l1", DeletedAt: d}}
	}
	got := s.deduplicateNotifications([]notification.ItemNotification{like(nil), like(&del), like(nil)})

	if len(got) != 2 {
		t.Fatalf("want like + cancel_like, got %d", len(got))
	}
}
