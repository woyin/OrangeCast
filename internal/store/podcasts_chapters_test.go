package store

import (
	"context"
	"testing"

	"github.com/woyin/orangecast/internal/models"
)

// TestMigration0095_ChaptersAndUploadMeta 验证 0095 迁移把章节与导入元数据列加到新库：
// episodes.chapters_json/chapters_url、uploads.description/author/thumbnail_url/source_url，
// 以及 speaker_mappings 表与清除触发器。
func TestMigration0095_ChaptersAndUploadMeta(t *testing.T) {
	s := newFreshTestStore(t)
	ctx := context.Background()
	if v, err := AppliedVersion(ctx, s.DB); err != nil || v < 95 {
		t.Fatalf("0095 应已应用: version=%d err=%v", v, err)
	}
	for _, col := range []struct{ table, column string }{
		{"episodes", "chapters_json"},
		{"episodes", "chapters_url"},
		{"uploads", "description"},
		{"uploads", "author"},
		{"uploads", "thumbnail_url"},
		{"uploads", "source_url"},
	} {
		ok, err := s.tableHasColumn(ctx, col.table, col.column)
		if err != nil || !ok {
			t.Errorf("%s.%s 缺失: %v", col.table, col.column, err)
		}
	}
	for _, name := range []string{"speaker_mappings", "speaker_mappings_episode_purge", "speaker_mappings_upload_purge"} {
		var n int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name=?`, name).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s 缺失: n=%d err=%v", name, n, err)
		}
	}

	// 章节 JSON 受 json_valid 约束：非法值必须被拒绝，而不是静默存成坏数据。
	p, err := s.CreatePodcast(ctx, "https://feed.example.com/json.xml", "约束播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: "g-json", Title: "e", AudioURL: "https://a.mp3"}}); err != nil {
		t.Fatal(err)
	}
	eps, err := s.ListEpisodes(ctx, p.ID)
	if err != nil || len(eps) != 1 {
		t.Fatalf("单集: %+v %v", eps, err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE episodes SET chapters_json='not json' WHERE id=?`, eps[0].ID); err == nil {
		t.Error("非法章节 JSON 应被 CHECK 约束拒绝")
	}
	feedUpdate := []models.Episode{{GUID: "g-json", Title: "e", AudioURL: "https://a.mp3", ChaptersURL: "https://a.example/chapters.json"}}
	if inserted, err := s.MergeEpisodes(ctx, p.ID, feedUpdate); err != nil || inserted != 0 {
		t.Fatalf("已有 GUID 必须复用: inserted=%d, err=%v", inserted, err)
	}
	pending, err := s.ListEpisodesMissingChapters(ctx, p.ID, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != eps[0].ID || pending[0].ChaptersURL != feedUpdate[0].ChaptersURL {
		t.Fatalf("旧单集应进入章节回补: %+v %v", pending, err)
	}
}

// TestSpeakerMappingDeletedWithSource 验证删除单集/上传时映射随触发器清除，
// 避免来源删除后仍残留实名映射。
func TestSpeakerMappingDeletedWithSource(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ep, _ := seedLearningExcerpt(t, s)
	if _, err := s.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload=?
		WHERE source_type='episode' AND source_id=? AND kind='transcript' AND version=1`,
		`{"segments":[{"id":"a","start":20,"end":30,"text":"甲","speaker":"SPEAKER_00"}]}`, ep); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, ep, 1, "SPEAKER_00", "张潇雨"); err != nil {
		t.Fatal(err)
	}
	// 直接删除单集行，验证 0095 的 AFTER DELETE 触发器清理映射。
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM episodes WHERE id=?`, ep); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM speaker_mappings WHERE source_id=?`, ep).Scan(&n); err != nil || n != 0 {
		t.Fatalf("来源删除后映射应清除: n=%d err=%v", n, err)
	}
}
