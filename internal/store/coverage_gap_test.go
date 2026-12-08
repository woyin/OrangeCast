package store

import (
	"errors"
	"testing"

	"github.com/woyin/orangecast/internal/models"
)

func TestPodcastOPMLLookupAndMark(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	if _, err := s.GetPodcastByFeedURL(ctx, "https://example.com/missing.xml"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("期望 ErrNotFound，得到 %v", err)
	}
	p, err := s.CreatePodcast(ctx, "https://example.com/opml.xml", "OPML 播客", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkPodcastOPMLPresent(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetPodcastByFeedURL(ctx, "https://example.com/opml.xml")
	if err != nil || got.ID != p.ID {
		t.Fatalf("按 feed_url 查询失败: %+v %v", got, err)
	}
	var opmlPresent int
	if err := s.DB.QueryRowContext(ctx, `SELECT opml_present FROM podcasts WHERE id=?`, p.ID).Scan(&opmlPresent); err != nil || opmlPresent != 1 {
		t.Fatalf("opml_present 应为 1，得到 %d (%v)", opmlPresent, err)
	}
}

func TestDeleteUploadAndListSourcesWithTranscripts(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	up, err := s.CreateUpload(ctx, "demo.mp3", "audio/mpeg", 1024)
	if err != nil {
		t.Fatal(err)
	}
	seedSnapshotTranscript(t, s, models.SourceUpload, up.ID, "上传转录")
	epID := seedSnapshotEpisode(t, s)
	seedSnapshotTranscript(t, s, models.SourceEpisode, epID, "播客转录")

	epSources, err := s.ListSourcesWithTranscripts(ctx, models.SourceEpisode)
	if err != nil || len(epSources) != 1 || epSources[0].ID != epID {
		t.Fatalf("episode 转录列表异常: %+v %v", epSources, err)
	}
	upSources, err := s.ListSourcesWithTranscripts(ctx, models.SourceUpload)
	if err != nil || len(upSources) != 1 || upSources[0].ID != up.ID {
		t.Fatalf("upload 转录列表异常: %+v %v", upSources, err)
	}

	if err := s.DeleteUpload(ctx, up.ID); err != nil {
		t.Fatalf("删除上传失败: %v", err)
	}
	if err := s.DeleteUpload(ctx, up.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("重复删除应返回 ErrNotFound，得到 %v", err)
	}
}

func TestCountNarrationsAndRetrySourceTranscription(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	epID := seedSnapshotEpisode(t, s)
	n, err := s.CountNarrationsForSource(ctx, models.SourceEpisode, epID)
	if err != nil || n != 0 {
		t.Fatalf("初始解说数应为 0，得到 %d (%v)", n, err)
	}
	if _, err := s.CreateNarration(ctx, models.SourceEpisode, epID, "hl-1", "zh-voice", "tts-model", "narrations/1.wav", 12.5, 50, "gemini"); err != nil {
		t.Fatal(err)
	}
	n, err = s.CountNarrationsForSource(ctx, models.SourceEpisode, epID)
	if err != nil || n != 1 {
		t.Fatalf("保存后解说数应为 1，得到 %d (%v)", n, err)
	}

	job, err := s.RetrySourceTranscription(ctx, models.SourceEpisode, epID)
	if err != nil || job == nil || job.JobType != models.JobTranscribe {
		t.Fatalf("重试转录应创建任务: %+v %v", job, err)
	}
	// 已入队来源不应重复创建任务。
	dup, err := s.RetrySourceTranscription(ctx, models.SourceEpisode, epID)
	if err != nil || dup != nil {
		t.Fatalf("已排队来源不应重复入队: %+v %v", dup, err)
	}
}

func TestLearningExcerptSearchTagsAndListing(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	ep, snap := seedLearningExcerpt(t, s)
	first, err := s.CreateLearningExcerpt(ctx, snap, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateLearningExcerptMeta(ctx, first.ID, "关于系统设计的笔记", []string{"架构", "效率"}); err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateLearningExcerpt(ctx, snap, []string{"c"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateLearningExcerptMeta(ctx, second.ID, "其他记录", []string{"随想"}); err != nil {
		t.Fatal(err)
	}

	tags, err := s.LearningExcerptTags(ctx)
	if err != nil || len(tags) != 3 {
		t.Fatalf("标签列表异常: %+v %v", tags, err)
	}
	byTag, err := s.SearchLearningExcerpts(ctx, "架构", "", 10, 0)
	if err != nil || len(byTag) != 1 || byTag[0].ID != first.ID {
		t.Fatalf("按标签检索异常: %+v %v", byTag, err)
	}
	byNote, err := s.SearchLearningExcerpts(ctx, "", "系统设计", 10, 0)
	if err != nil || len(byNote) != 1 || byNote[0].ID != first.ID {
		t.Fatalf("按备注检索异常: %+v %v", byNote, err)
	}
	one, err := s.LearningExcerptListing(ctx, first.ID)
	if err != nil || len(one) != 1 || one[0].ID != first.ID {
		t.Fatalf("按 ID 读取片段列表异常: %+v %v", one, err)
	}
	forSource, err := s.ListLearningExcerptsForSource(ctx, models.SourceEpisode, ep)
	if err != nil || len(forSource) != 2 {
		t.Fatalf("按来源列出片段异常: %+v %v", forSource, err)
	}
}
