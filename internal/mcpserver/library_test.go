package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
	"github.com/woyin/orangecast/internal/testdb"
)

func seedLibrary(t *testing.T) (*store.Store, string) {
	t.Helper()
	s, err := testdb.Open(filepath.Join(t.TempDir(), "t.db"), "../store/migrations", store.Open)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p, _ := s.CreatePodcast(ctx, "https://f.xml", "Pod", "", "")
	s.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: "g1", Title: "好莱坞沟通课", AudioURL: "https://a.mp3"}})
	eps, _ := s.ListEpisodes(ctx, p.ID)
	id := eps[0].ID
	job, _ := s.EnqueueJob(ctx, models.SourceEpisode, id, models.JobTranscribe)
	vt, _ := s.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "1", job.ID,
		`{"segments":[{"id":"seg-0001","start":75,"end":80,"text":"通胀是物价上升"}]}`)
	s.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, vt)
	card := `{"title":"通胀解析","summary":{"text":"概览","citations":["seg-0001"]},"keyPoints":[{"content":"要点","description":"d","citations":["seg-0001"]}],"chapters":[],"quotes":[{"text":"通胀是物价上升","citations":["seg-0001"]}],"tags":["经济","宏观"]}`
	vc, _ := s.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindKnowledgeCard, "groq", "m", "1", job.ID, card)
	s.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindKnowledgeCard, vc)
	if err := s.IndexSearch(ctx, models.SourceEpisode, id, "好莱坞沟通课", "概览", []provider.Segment{{ID: "seg-0001", Start: 75, End: 80, Text: "通胀是物价上升"}}); err != nil {
		t.Fatal(err)
	}
	return s, id
}

func call(t *testing.T, tool Tool, args string) (string, error) {
	t.Helper()
	return tool.Run(context.Background(), json.RawMessage(args))
}

func toolByName(t *testing.T, tools []Tool, name string) Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("no tool %s", name)
	return Tool{}
}

func TestLibraryTools(t *testing.T) {
	s, id := seedLibrary(t)
	tools := LibraryTools(s, "https://oc.example/")

	search := toolByName(t, tools, "search_library")
	out, err := call(t, search, `{"query":"通胀","limit":5}`)
	if err != nil || !strings.Contains(out, "好莱坞沟通课") || !strings.Contains(out, "https://oc.example/sources/episode/"+id) {
		t.Fatalf("search: %q %v", out, err)
	}
	if !strings.Contains(out, "@ 1:15") || !strings.Contains(out, "?t=75.0") {
		t.Errorf("命中片段应带时间与跳转链接: %q", out)
	}
	if out, _ := call(t, search, `{"query":"完全无关的量子计算"}`); !strings.Contains(out, "没有找到") {
		t.Errorf("无命中: %q", out)
	}
	for _, bad := range []string{`{}`, `{"query":"  "}`, `nope`} {
		if _, err := call(t, search, bad); err == nil {
			t.Errorf("search %s 应报参数错误", bad)
		}
	}

	get := toolByName(t, tools, "get_source")
	out, err = call(t, get, `{"source_type":"episode","source_id":"`+id+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# 通胀解析", "来源页：https://oc.example/sources/episode/" + id, "知识卡片版本 v1（当前版本）", "## 摘要（AI 归纳·非原文）", "概览", "关键要点（AI 归纳·非原文）", "金句（逐字原文）", "> 通胀是物价上升", "标签（AI 分类）：经济、宏观"} {
		if !strings.Contains(out, want) {
			t.Errorf("get_source 应含 %q: %s", want, out)
		}
	}
	for _, bad := range []string{`{"source_type":"episode"}`, `nope`, `{"source_type":"episode","source_id":"missing"}`} {
		if _, err := call(t, get, bad); err == nil {
			t.Errorf("get_source %s 应报错", bad)
		}
	}
	// 卡片数据损坏。
	if _, err := s.DB.Exec(`UPDATE artifact_versions SET payload='{bad' WHERE kind=?`, store.KindKnowledgeCard); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, get, `{"source_type":"episode","source_id":"`+id+`"}`); err == nil || !strings.Contains(err.Error(), "损坏") {
		t.Errorf("损坏: %v", err)
	}
}

func TestListSnipsTool(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	tools := LibraryTools(s, "https://oc.example")
	list := toolByName(t, tools, "list_snips")
	if out, err := call(t, list, ``); err != nil || !strings.Contains(out, "还没有") {
		t.Fatalf("空: %q %v", out, err)
	}
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, id, "a.mp3", "mp3", 100, "sha-mcp"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.FreezeSourceSnapshot(ctx, models.SourceEpisode, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0001"}); err != nil {
		t.Fatal(err)
	}
	out, err := call(t, list, `{"limit":3}`)
	if err != nil || !strings.Contains(out, "通胀是物价上升") || !strings.Contains(out, "好莱坞沟通课") || !strings.Contains(out, "?t=75.0") {
		t.Errorf("list_snips: %q %v", out, err)
	}
	s.DB.Close()
	if _, err := call(t, list, `{}`); err == nil {
		t.Error("库关闭后应报错")
	}
	if _, err := call(t, toolByName(t, tools, "search_library"), `{"query":"通胀"}`); err == nil {
		t.Error("库关闭后检索应报错")
	}
}

func TestClampAndLabels(t *testing.T) {
	if clamp(0, 8, 20) != 8 || clamp(-1, 8, 20) != 8 || clamp(5, 8, 20) != 5 || clamp(99, 8, 20) != 20 {
		t.Error("clamp")
	}
	if timeLabel(65, false) != "" || timeLabel(65, true) != "@ 1:05" {
		t.Error("timeLabel")
	}
	if startOf(store.KnowledgeSearchHit{Position: 9}) != 0 || startOf(store.KnowledgeSearchHit{Position: 9, SegmentID: "s"}) != 9 {
		t.Error("startOf")
	}
	if got := renderCard(&provider.KnowledgeCard{Title: "T"}, "u", 0, 0); got != "# T\n来源页：u\n\n" {
		t.Errorf("minimal card: %q", got)
	}
	withMentions := renderCard(&provider.KnowledgeCard{Title: "T", Mentions: []provider.Mention{{Name: "《原则》", Note: "达利欧"}}}, "u", 0, 0)
	if !strings.Contains(withMentions, "《原则》") {
		t.Errorf("mentions missing: %q", withMentions)
	}
}

func TestExtendedMCPTools_SegmentsNotesQuestions(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	tools := LibraryTools(s, "https://oc.example")

	// get_transcript_segments
	segTool := toolByName(t, tools, "get_transcript_segments")
	out, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","start_seconds":70,"end_seconds":90}`)
	if err != nil || !strings.Contains(out, "通胀是物价上升") {
		t.Fatalf("get_transcript_segments: %q %v", out, err)
	}
	if outEmpty, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","start_seconds":200,"end_seconds":300}`); err != nil || !strings.Contains(outEmpty, "没有匹配") {
		t.Errorf("empty range: %q %v", outEmpty, err)
	}
	for _, bad := range []string{`{}`, `{"source_type":"episode","source_id":"missing"}`} {
		if _, err := call(t, segTool, bad); err == nil {
			t.Errorf("segTool %s should fail", bad)
		}
	}

	// list_notes
	notesTool := toolByName(t, tools, "list_notes")
	if out0, err := call(t, notesTool, `{}`); err != nil || !strings.Contains(out0, "还没有") {
		t.Fatalf("empty notes: %q %v", out0, err)
	}
	if outSrc0, err := call(t, notesTool, `{"source_type":"episode","source_id":"`+id+`"}`); err != nil || !strings.Contains(outSrc0, "还没有") {
		t.Fatalf("empty source notes: %q %v", outSrc0, err)
	}
	if _, err := s.CreateOwnerNote(ctx, models.OwnerNote{
		SourceType:     "episode",
		SourceID:       id,
		Kind:           "owner_reflection",
		Content:        "我的宏观理解",
		CitationsJSON:  "[]",
		ReferencesJSON: `["seg-0001"]`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateOwnerNote(ctx, models.OwnerNote{
		SourceType:     "episode",
		SourceID:       id,
		Kind:           "source_note",
		Content:        "原文通胀摘记",
		CitationsJSON:  `["seg-0001"]`,
		ReferencesJSON: "[]",
	}); err != nil {
		t.Fatal(err)
	}
	outNotes, err := call(t, notesTool, `{"source_type":"episode","source_id":"`+id+`"}`)
	if err != nil || !strings.Contains(outNotes, "我的宏观理解") || !strings.Contains(outNotes, "来源笔记") {
		t.Fatalf("list_notes by source: %q %v", outNotes, err)
	}
	outGlobalNotes, err := call(t, notesTool, `{"limit":5}`)
	if err != nil || !strings.Contains(outGlobalNotes, "宏观理解") && !strings.Contains(outGlobalNotes, "通胀摘记") {
		t.Fatalf("list_notes global: %q %v", outGlobalNotes, err)
	}

	// list_questions
	qTool := toolByName(t, tools, "list_questions")
	if outQ0, err := call(t, qTool, `{}`); err != nil || !strings.Contains(outQ0, "还没有") {
		t.Fatalf("empty questions: %q %v", outQ0, err)
	}
	if _, err := s.CreateLearningQuestion(ctx, store.LearningQuestion{Body: "通胀如何传导到利率？", Goal: "弄清传导机制"}); err != nil {
		t.Fatal(err)
	}
	outQ, err := call(t, qTool, `{"status":"active"}`)
	if err != nil || !strings.Contains(outQ, "通胀如何传导到利率") {
		t.Fatalf("list_questions: %q %v", outQ, err)
	}
}

// 历史版本可回读：version 参数必须读到旧卡片，并明确标出“历史/当前”。
func TestGetSourceHistoricalVersion(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	var jobID string
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1`, id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindKnowledgeCard, "groq", "m", "2", jobID,
		`{"title":"通胀解析 v2","summary":{"text":"新版摘要","citations":["seg-0001"]},"quotes":[],"keyPoints":[],"tags":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindKnowledgeCard, v2); err != nil {
		t.Fatal(err)
	}
	get := toolByName(t, LibraryTools(s, "https://oc.example"), "get_source")
	out, err := call(t, get, `{"source_type":"episode","source_id":"`+id+`","version":1}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# 通胀解析", "知识卡片版本 v1（历史版本；当前 v2）", "概览"} {
		if !strings.Contains(out, want) {
			t.Errorf("历史版本读取缺少 %q: %s", want, out)
		}
	}
	if strings.Contains(out, "新版摘要") {
		t.Error("version=1 不应读到 v2 内容")
	}
	for _, bad := range []string{`{"source_type":"episode","source_id":"` + id + `","version":99}`, `{"source_type":"nope","source_id":"x"}`, `{"source_type":"episode","source_id":"x","version":-1}`} {
		if _, err := call(t, get, bad); err == nil {
			t.Errorf("get_source %s 应报错", bad)
		}
	}
}

// 说话人实名只来自确认过的映射，并说明适用范围；未确认标签保持原样。
func TestTranscriptSpeakerMappingScope(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	var jobID string
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1`, id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "1", jobID,
		`{"segments":[{"id":"seg-0001","start":0,"end":5,"text":"第一句","speaker":"SPEAKER_00"},{"id":"seg-0002","start":5,"end":9,"text":"第二句","speaker":"SPEAKER_01"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, v2); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSpeakerMapping(ctx, models.SourceEpisode, id, v2, "SPEAKER_00", "主持人张三"); err != nil {
		t.Fatal(err)
	}
	segTool := toolByName(t, LibraryTools(s, "https://oc.example"), "get_transcript_segments")
	out, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"转录版本 v2（当前版本）", "说话人实名仅来自该转录版本已确认的映射", "[主持人张三] 第一句", "[SPEAKER_01] 第二句"} {
		if !strings.Contains(out, want) {
			t.Errorf("缺少 %q: %s", want, out)
		}
	}
	if strings.Contains(out, "[SPEAKER_00]") {
		t.Error("已确认的标签不应再显示原始标签")
	}
	// 历史版本未确认映射：实名不得跨版本泄漏。
	hist, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","version":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hist, "主持人张三") || !strings.Contains(hist, "未确认") {
		t.Errorf("历史版本不应套用其它版本的实名: %s", hist)
	}
	if _, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","start_seconds":30,"end_seconds":10}`); err == nil {
		t.Error("end<=start 应报错")
	}
	if _, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","start_seconds":-1}`); err == nil {
		t.Error("负时间应报错")
	}
}

// Snip 原文必须来自自己的冻结快照：转录更新后同一 Segment ID 指向不同文字时不得误用。
func TestListSnipsUsesOwnSnapshot(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	tools := LibraryTools(s, "https://oc.example")
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, id, "a.mp3", "mp3", 100, "sha-snap"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.FreezeSourceSnapshot(ctx, models.SourceEpisode, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0001"}); err != nil {
		t.Fatal(err)
	}
	var jobID string
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1`, id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "2", jobID,
		`{"segments":[{"id":"seg-0001","start":75,"end":80,"text":"完全不同的新转写文字"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, v2); err != nil {
		t.Fatal(err)
	}
	out, err := call(t, toolByName(t, tools, "list_snips"), `{"limit":5}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "通胀是物价上升") || strings.Contains(out, "完全不同的新转写文字") {
		t.Errorf("Snip 原文应来自冻结快照: %s", out)
	}
	if !strings.Contains(out, "原文（转录快照 v1）") {
		t.Errorf("应标出快照版本: %s", out)
	}
}

// 参数校验：未知状态、格式错误、超长查询都要显式报错。
func TestExtendedToolArgumentValidation(t *testing.T) {
	s, _ := seedLibrary(t)
	tools := LibraryTools(s, "https://oc.example")
	notes := toolByName(t, tools, "list_notes")
	q := toolByName(t, tools, "list_questions")
	for _, bad := range []string{`{"status":"running"}`, `{"status":"done"}`, `not-json`, `{"query":"` + strings.Repeat("长", 201) + `"}`} {
		if _, err := call(t, q, bad); err == nil {
			t.Errorf("list_questions %s 应报错", bad)
		}
	}
	if out, err := call(t, q, `{"status":"resolved"}`); err != nil || !strings.Contains(out, "还没有") {
		t.Errorf("合法但无结果的状态应正常返回: %q %v", out, err)
	}
	if _, err := call(t, notes, `{"source_type":"episode"}`); err == nil {
		t.Error("只给 source_type 应报错")
	}
	if _, err := call(t, notes, `{"source_type":"podcast","source_id":"x"}`); err == nil {
		t.Error("非法 source_type 应报错")
	}
	if _, err := call(t, notes, `[]`); err == nil {
		t.Error("数组参数应报错")
	}
}

// 参数解码与版本校验：格式错误、非法版本与不存在的版本都必须显式报错。
func TestExtendedToolDecodeAndVersionValidation(t *testing.T) {
	s, id := seedLibrary(t)
	tools := LibraryTools(s, "https://oc.example")
	snips := toolByName(t, tools, "list_snips")
	segs := toolByName(t, tools, "get_transcript_segments")
	for _, bad := range []string{`nope`, `{"limit":"three"}`, `[]`} {
		if _, err := call(t, snips, bad); err == nil {
			t.Errorf("list_snips %s 应报参数错误", bad)
		}
	}
	for _, bad := range []string{`nope`, `{"source_type":"episode","source_id":"` + id + `","version":-1}`} {
		if _, err := call(t, segs, bad); err == nil {
			t.Errorf("get_transcript_segments %s 应报错", bad)
		}
	}
	if _, err := call(t, segs, `{"source_type":"episode","source_id":"`+id+`","version":99}`); err == nil || !strings.Contains(err.Error(), "v99") {
		t.Errorf("不存在的转录版本应报错并标出编号: %v", err)
	}
}

// 快照失效时片段仍需保留并说明证据不可读；个人备注要标为“非原文”。
func TestListSnipsInvalidSnapshotAndNote(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	tools := LibraryTools(s, "https://oc.example")
	if err := s.UpsertEvidenceAudio(ctx, models.SourceEpisode, id, "a.mp3", "mp3", 100, "sha-invalid"); err != nil {
		t.Fatal(err)
	}
	snap, err := s.FreezeSourceSnapshot(ctx, models.SourceEpisode, id)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0001"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateLearningExcerptMeta(ctx, e.ID, "这段对我很重要", []string{"经济"}); err != nil {
		t.Fatal(err)
	}
	out, err := call(t, toolByName(t, tools, "list_snips"), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "个人备注（非原文）：这段对我很重要") {
		t.Errorf("片段备注应标为非原文: %s", out)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE source_snapshots SET status=? WHERE id=?`, models.SnapshotPurged, snap.ID); err != nil {
		t.Fatal(err)
	}
	out, err = call(t, toolByName(t, tools, "list_snips"), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "快照已失效，无法读取原文（片段仍保留）") {
		t.Errorf("快照失效时应说明证据不可读: %s", out)
	}
	if !strings.Contains(out, "好莱坞沟通课") {
		t.Errorf("快照失效时片段本身仍需列出: %s", out)
	}
}

// 时间窗口与 limit：窗口外的片段必须跳过，limit 只返回前 N 段，损坏数据必须报错。
func TestTranscriptWindowFilterAndLimit(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	var jobID string
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1`, id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := s.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "2", jobID,
		`{"segments":[{"id":"seg-0001","start":0,"end":5,"text":"开场白"},{"id":"seg-0002","start":600,"end":610,"text":"结尾句"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, v2); err != nil {
		t.Fatal(err)
	}
	segTool := toolByName(t, LibraryTools(s, "https://oc.example"), "get_transcript_segments")
	out, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","end_seconds":60}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "开场白") || strings.Contains(out, "结尾句") {
		t.Errorf("窗口外的片段必须跳过: %s", out)
	}
	out, err = call(t, segTool, `{"source_type":"episode","source_id":"`+id+`","limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "开场白") || strings.Contains(out, "结尾句") {
		t.Errorf("limit=1 只应返回第一段: %s", out)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload='{bad' WHERE kind=?`, store.KindTranscript); err != nil {
		t.Fatal(err)
	}
	if _, err := call(t, segTool, `{"source_type":"episode","source_id":"`+id+`"}`); err == nil || !strings.Contains(err.Error(), "损坏") {
		t.Errorf("损坏的转录数据应报错: %v", err)
	}
}

// limit 截断：笔记与学习问题最多返回 limit 条。
func TestListLimitsTruncateResults(t *testing.T) {
	s, id := seedLibrary(t)
	ctx := context.Background()
	tools := LibraryTools(s, "https://oc.example")
	for _, content := range []string{"第一条笔记", "第二条笔记"} {
		if _, err := s.CreateOwnerNote(ctx, models.OwnerNote{SourceType: "episode", SourceID: id, Kind: "source_note", Content: content, CitationsJSON: `["seg-0001"]`, ReferencesJSON: "[]"}); err != nil {
			t.Fatal(err)
		}
	}
	notes := toolByName(t, tools, "list_notes")
	out, err := call(t, notes, `{"source_type":"episode","source_id":"`+id+`","limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "第一条笔记") && !strings.Contains(out, "第二条笔记") {
		t.Fatalf("limit=1 应返回其中一条笔记: %s", out)
	}
	if strings.Contains(out, "\n2. ") {
		t.Errorf("list_notes limit=1 只能返回一条: %s", out)
	}
	for _, body := range []string{"第一个问题", "第二个问题"} {
		if _, err := s.CreateLearningQuestion(ctx, store.LearningQuestion{Body: body, Goal: "弄清机制"}); err != nil {
			t.Fatal(err)
		}
	}
	qTool := toolByName(t, tools, "list_questions")
	outQ, err := call(t, qTool, `{"limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outQ, "第一个问题") && !strings.Contains(outQ, "第二个问题") {
		t.Fatalf("limit=1 应返回其中一个问题: %s", outQ)
	}
	if strings.Contains(outQ, "\n2. ") {
		t.Errorf("list_questions limit=1 只能返回一条: %s", outQ)
	}
}

// 库不可用时只读工具必须返回错误，而不是静默返回空结果。
func TestReadToolsSurfaceStoreErrors(t *testing.T) {
	s, _ := seedLibrary(t)
	tools := LibraryTools(s, "https://oc.example")
	s.DB.Close()
	if _, err := call(t, toolByName(t, tools, "list_notes"), `{}`); err == nil {
		t.Error("检索笔记失败应报错")
	}
	if _, err := call(t, toolByName(t, tools, "list_notes"), `{"source_type":"episode","source_id":"x"}`); err == nil {
		t.Error("按来源列出笔记失败应报错")
	}
	if _, err := call(t, toolByName(t, tools, "list_questions"), `{}`); err == nil {
		t.Error("列出学习问题失败应报错")
	}
}
