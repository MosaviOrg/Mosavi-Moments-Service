package service

import (
	"testing"

	modelGorm "github.com/MosaviOrg/Mosavi-Moments-Service/internal/model/gorm"
	"github.com/MosaviOrg/Mosavi-Moments-Service/internal/util/constant"
)

// Every client gets the same preview: media with a thumbnail are included and keep it (no per-version fallback that
// drops them). URLs are placeholders.
func TestPreviewKeepsMediaWithThumbnail(t *testing.T) {
	posts := []modelGorm.Post{
		{EventID: "p1", MediaList: modelGorm.MediaList{
			{Type: constant.MediaTypeImage, URL: "https://files.example/i1", Thumbnail: "https://files.example/i1-thumb"},
			{Type: constant.MediaTypeAudio, URL: "https://files.example/a1"},
		}},
		{EventID: "p2", MediaList: modelGorm.MediaList{
			{Type: constant.MediaTypeVideo, URL: "https://files.example/v1", Cover: "https://files.example/v1-cover", Thumbnail: "https://files.example/v1-thumb"},
			{Type: constant.MediaTypeImage, URL: "https://files.example/i1"}, // duplicate URL
		}},
	}

	preview := (&SquareService{}).extractPreviewMedia(posts)

	if len(preview.MediaList) != 2 {
		t.Fatalf("preview has %d items, want 2: %+v", len(preview.MediaList), preview.MediaList)
	}

	if c := preview.MediaList[0].Content; preview.MediaList[0].Type != constant.MediaTypeImage || c.URL != "https://files.example/i1" || c.Thumbnail != "https://files.example/i1-thumb" {
		t.Fatalf("first item = %+v", preview.MediaList[0])
	}

	if c := preview.MediaList[1].Content; preview.MediaList[1].Type != constant.MediaTypeVideo || c.Cover != "https://files.example/v1-cover" || c.Thumbnail != "https://files.example/v1-thumb" {
		t.Fatalf("second item = %+v", preview.MediaList[1])
	}
}
