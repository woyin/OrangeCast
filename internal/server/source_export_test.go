package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/markdown"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/notesync"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

func seedExportableEpisode(t *testing.T, srv *Server) string {
	t.Helper()
	ctx := context.Background()
	p, _ := srv.store.CreatePodcast(ctx, "https://f.xml", "Pod", "", "")
	srv.store.MergeEpisodes(ctx, p.ID, []models.Episode{{GUID: "g1", Title: "Ep", AudioURL: "https://a.mp3"}})
	eps, _ := srv.store.ListEpisodes(ctx, p.ID)
	id := eps[0].ID
	job, _ := srv.store.EnqueueJob(ctx, models.SourceEpisode, id, models.JobTranscribe)
	vt, _ := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "1", job.ID,
		`{"segments":[{"id":"seg-0001","start":7,"end":12,"text":"通胀是物价上升"}]}`)
	srv.store.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, vt)
	card := `{"title":"通胀解析","summary":{"text":"概览","citations":["seg-0001"]},"keyPoints":[{"content":"要点","description":"d","citations":["seg-0001"]}],"chapters":[],"quotes":[{"text":"通胀是物价上升","citations":["seg-0001"]}],"tags":[]}`
	vc, _ := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindKnowledgeCard, "groq", "m", "1", job.ID, card)
	srv.store.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindKnowledgeCard, vc)
	srv.store.DB.ExecContext(ctx, `UPDATE episodes SET processing_status='processed' WHERE id=?`, id)
	return id
}

func TestSourceExport(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "export@example.com", "password123")
	id := seedExportableEpisode(t, srv)

	var got struct{ Highlights []notesync.Highlight }
	var auth string
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer rw.Close()
	vault := filepath.Join(t.TempDir(), "vault")
	srv.cfg.ObsidianExportDir = vault

	csrf := ""
	for _, c := range doWithCookie(srv, cookie, http.MethodGet, "/dashboard").Result().Cookies() {
		if c.Name == "cwp_csrf" {
			csrf = c.Value
		}
	}
	post := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"_csrf": {csrf}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		req.AddCookie(&http.Cookie{Name: "cwp_csrf", Value: csrf})
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	msgOf := func(rec *httptest.ResponseRecorder) (string, string) {
		u, _ := url.Parse(rec.Header().Get("Location"))
		return u.Query().Get("export_msg"), u.Query().Get("export_ok")
	}
	base := "/sources/episode/" + id + "/export/"

	// 未配置 token
	if msg, ok := msgOf(post(base + "readwise")); ok == "1" || !strings.Contains(msg, "READWISE_TOKEN") {
		t.Errorf("未配置应失败：%q %q", msg, ok)
	}
	// 配置后推送：金句与要点各一条
	srv.readwise = &notesync.Readwise{Token: "tok", Endpoint: rw.URL}
	rec := post(base + "readwise")
	if msg, ok := msgOf(rec); ok != "1" || !strings.Contains(msg, "2 条") {
		t.Errorf("推送结果：%q %q", msg, ok)
	}
	if auth != "Token tok" || len(got.Highlights) != 2 || got.Highlights[0].Text != "通胀是物价上升" || got.Highlights[0].Location != 7 {
		t.Errorf("推送内容：%q %+v", auth, got.Highlights)
	}
	// Obsidian
	rec = post(base + "obsidian")
	if msg, ok := msgOf(rec); ok != "1" || !strings.Contains(msg, "通胀解析") {
		t.Errorf("obsidian 结果：%q %q", msg, ok)
	}
	if b, err := os.ReadFile(filepath.Join(vault, "通胀解析.md")); err != nil || !strings.Contains(string(b), "通胀解析") {
		t.Errorf("vault 文件：%v", err)
	}
	// 详情页：已配置时出现入口，且回显结果
	page := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id+"?export_ok=1&export_msg="+url.QueryEscape("已推送 2 条高光到 Readwise")).Body.String()
	for _, want := range []string{"推送高光到 Readwise", "写入 Obsidian vault", "已推送 2 条高光到 Readwise"} {
		if !strings.Contains(page, want) {
			t.Errorf("详情页应含 %q", want)
		}
	}
	// 未知目标、GET、无卡片、未配置目录
	if rec := post(base + "nope"); rec.Code != http.StatusNotFound {
		t.Errorf("未知目标应 404，实际 %d", rec.Code)
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, base+"readwise"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET 应 405，实际 %d", rec.Code)
	}
	srv.cfg.ObsidianExportDir = ""
	if msg, ok := msgOf(post(base + "obsidian")); ok == "1" || !strings.Contains(msg, "OBSIDIAN_EXPORT_DIR") {
		t.Errorf("未配置目录：%q %q", msg, ok)
	}
	if msg, ok := msgOf(post("/sources/episode/no-such/export/readwise")); ok == "1" || msg == "" {
		t.Errorf("无卡片应失败：%q %q", msg, ok)
	}
	// 配置了 token 但目标不可达 → 回显错误
	srv.readwise = &notesync.Readwise{Token: "tok", Endpoint: "http://127.0.0.1:1"}
	if msg, ok := msgOf(post(base + "readwise")); ok == "1" || !strings.Contains(msg, "Readwise") {
		t.Errorf("推送失败应回显：%q %q", msg, ok)
	}
	// 没有高光可推
	srv.readwise = &notesync.Readwise{Token: "tok", Endpoint: rw.URL}
	srv.store.DB.ExecContext(context.Background(), `UPDATE artifact_versions SET payload=json_set(payload,'$.quotes',json('[]'),'$.keyPoints',json('[]')) WHERE kind=?`, store.KindKnowledgeCard)
	if msg, _ := msgOf(post(base + "readwise")); !strings.Contains(msg, "没有可推送") {
		t.Errorf("空卡片：%q", msg)
	}
}

// 转录里带说话人时，转录稿只在说话人变化处显示一次标签。
func TestSourceDetailShowsSpeakerLabels(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "speaker@example.com", "password123")
	id := seedExportableEpisode(t, srv)
	ctx := context.Background()
	var jobID string // 种子数据已入队过转录任务，重复入队会返回 nil，直接取已有的
	if err := srv.store.DB.QueryRowContext(ctx, `SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1`, id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "1", jobID,
		`{"segments":[{"id":"seg-0001","start":0,"end":5,"text":"第一句","speaker":"主持人"},{"id":"seg-0002","start":5,"end":9,"text":"第二句","speaker":"主持人"},{"id":"seg-0003","start":9,"end":12,"text":"第三句","speaker":"嘉宾"},{"id":"seg-0004","start":12,"end":15,"text":"无标签句"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	srv.store.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, v2)
	body := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id).Body.String()
	if n := strings.Count(body, `<strong class="speaker">主持人</strong>`); n != 1 {
		t.Errorf("连续同一说话人只标一次，实际 %d 次", n)
	}
	if !strings.Contains(body, `<strong class="speaker">嘉宾</strong>`) {
		t.Error("换人时应出现新标签")
	}
	if strings.Count(body, `class="speaker"`) != 2 {
		t.Error("没有 speaker 的句子不应产生标签")
	}
}

// exportPost 带 session + CSRF 提交导出表单（与浏览器路径一致）。
func exportPost(t *testing.T, srv *Server, cookie *http.Cookie, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	csrf := ""
	for _, c := range rec.Result().Cookies() {
		if c.Name == "cwp_csrf" {
			csrf = c.Value
		}
	}
	form := strings.NewReader(url.Values{"_csrf": {csrf}}.Encode())
	req2 := httptest.NewRequest(http.MethodPost, path, form)
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.AddCookie(cookie)
	req2.AddCookie(&http.Cookie{Name: "cwp_csrf", Value: csrf})
	rec2 := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec2, req2)
	return rec2
}

func exportMsg(t *testing.T, rec *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("重定向地址无效: %v", err)
	}
	return u.Query().Get("export_msg"), u.Query().Get("export_ok")
}

// seedPersonalExportMaterial 在冻结快照上保存 Snip、两类笔记与一条练习问题。
func seedPersonalExportMaterial(t *testing.T, srv *Server, id string) string {
	t.Helper()
	ctx := context.Background()
	if err := srv.store.UpsertEvidenceAudio(ctx, models.SourceEpisode, id, "a.mp3", "mp3", 100, "sha-export"); err != nil {
		t.Fatal(err)
	}
	snap, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, id)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := srv.store.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0001"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.UpdateLearningExcerptMeta(ctx, ex.ID, "值得复听", []string{"通胀"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.CreateOwnerNote(ctx, models.OwnerNote{
		SourceType: string(models.SourceEpisode), SourceID: id, Kind: "source_note",
		Content: "来源笔记：通胀是物价上升", CitationsJSON: `["seg-0001"]`, ReferencesJSON: "[]",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.CreateOwnerNote(ctx, models.OwnerNote{
		SourceType: string(models.SourceEpisode), SourceID: id, Kind: "owner_reflection",
		Content: "我的理解：先看工资增速", CitationsJSON: "[]", ReferencesJSON: `["seg-0001"]`,
	}); err != nil {
		t.Fatal(err)
	}
	var jobID string
	if err := srv.store.DB.QueryRowContext(ctx, "SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1", id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	_, err = srv.store.ReplaceReviewQuestions(ctx, models.SourceEpisode, id, "通胀解析", 1,
		[]provider.PracticeItem{{Question: "通胀会怎样影响债券？", Citations: []string{"seg-0001"}, AnswerHint: "先看名义利率"}},
		[]provider.Segment{{ID: "seg-0001", Start: 7, End: 12, Text: "通胀是物价上升"}}, "groq", "m", jobID)
	if err != nil {
		t.Fatal(err)
	}
	return snap.ID
}

// 转录更新后，Snip 原文必须仍取自自己的冻结快照，并标出历史/当前身份。
func TestSourceExportHistoricalSnipEvidence(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "history@example.com", "history-pass-1")
	id := seedExportableEpisode(t, srv)
	snapID := seedPersonalExportMaterial(t, srv, id)
	ctx := context.Background()
	var jobID string
	if err := srv.store.DB.QueryRowContext(ctx, "SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1", id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "2", jobID,
		`{"segments":[{"id":"seg-0001","start":7,"end":12,"text":"另一段完全不同的新转写文字"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, v2); err != nil {
		t.Fatal(err)
	}
	rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id+"/download")
	if rec.Code != http.StatusOK {
		t.Fatalf("下载失败: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"card_version: 1", "transcript_version: 2",
		"通胀是物价上升",
		"证据：转录快照 v1（历史；当前转录 v2）",
		"/evidence/" + snapID + "?t=7.0",
		"个人备注（非原文）：值得复听",
		"AI 归纳·非原文",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("导出缺少 %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "另一段完全不同的新转写文字") {
		t.Error("Snip 不得因复用 Segment ID 而指向新转录文字")
	}
}

// 外发前预览逐项列出将发送的个人素材；未登录与缺 CSRF 都被拒绝。
func TestSourceExportPreviewAndPermission(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "preview@example.com", "preview-pass-1")
	id := seedExportableEpisode(t, srv)
	seedPersonalExportMaterial(t, srv, id)

	rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id+"/export/preview")
	if rec.Code != http.StatusOK {
		t.Fatalf("预览失败: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"外发预览：《通胀解析》",
		"依据版本：知识卡片 v1；转录 v1",
		"Snip 1（逐字原文）",
		"证据：转录快照 v1（当前）",
		"个人备注（非原文）：值得复听",
		"来源笔记（带引用，可核验）",
		"我的理解（个人文本，非原文）",
		"练习问题 1（问题原文；提示为 AI 非原文）",
		"Notion 每次新建一页，不自动更新已有页面",
		"Obsidian 只覆盖本来源自己的同名文件",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("预览缺少 %q:\n%s", want, body)
		}
	}
	if rec := exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/preview"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("带 CSRF 的 POST 预览应 405，实际 %d", rec.Code)
	}
	// 未登录：路由层 RequireAuth 先拒绝。
	anon := doWithCookie(srv, nil, http.MethodGet, "/sources/episode/"+id+"/export/preview")
	if anon.Code != http.StatusSeeOther || !strings.HasPrefix(anon.Header().Get("Location"), "/login") {
		t.Errorf("未登录预览应跳转登录，实际 %d %s", anon.Code, anon.Header().Get("Location"))
	}
	// 已登录但缺 CSRF：拒绝写操作。
	noCSRF := httptest.NewRequest(http.MethodPost, "/sources/episode/"+id+"/export/readwise", nil)
	noCSRF.AddCookie(cookie)
	rec3 := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec3, noCSRF)
	if rec3.Code != http.StatusForbidden {
		t.Errorf("缺 CSRF 应 403，实际 %d", rec3.Code)
	}
}

// 同一来源按 target 预览：每个目标只列该路径实际发送/写入的条目。
func TestSourceExportPreviewPerTarget(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "target@example.com", "target-pass-1")
	id := seedExportableEpisode(t, srv)
	seedPersonalExportMaterial(t, srv, id)
	ctx := context.Background()
	// 可区分的卡片文本：摘要、要点、金句各自独立，便于核对“预览 = 实际载荷”。
	card := `{"title":"通胀解析","summary":{"text":"摘要甲","citations":["seg-0001"]},"keyPoints":[{"content":"要点甲","description":"释义甲","citations":["seg-0001"]}],"chapters":[],"quotes":[{"text":"金句甲","citations":["seg-0001"]}],"tags":[]}`
	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload=? WHERE source_type='episode' AND source_id=? AND kind=?`, card, id, store.KindKnowledgeCard); err != nil {
		t.Fatal(err)
	}
	// 第二条 Snip 的快照随后失效：Readwise 应跳过它并写明原因。
	var jobID string
	if err := srv.store.DB.QueryRowContext(ctx, "SELECT id FROM processing_jobs WHERE source_id=? LIMIT 1", id).Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	v2, err := srv.store.CreateArtifactVersion(ctx, models.SourceEpisode, id, store.KindTranscript, "groq", "m", "2", jobID,
		`{"segments":[{"id":"seg-0001","start":7,"end":12,"text":"通胀是物价上升"},{"id":"seg-0002","start":15,"end":20,"text":"第二段原文"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SetCurrentVersion(ctx, models.SourceEpisode, id, store.KindTranscript, v2); err != nil {
		t.Fatal(err)
	}
	snap2, err := srv.store.FreezeSourceSnapshot(ctx, models.SourceEpisode, id)
	if err != nil {
		t.Fatal(err)
	}
	ex2, err := srv.store.CreateLearningExcerpt(ctx, snap2.ID, []string{"seg-0002"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.UpdateLearningExcerptMeta(ctx, ex2.ID, "第二条", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE source_snapshots SET status='purged' WHERE id=?`, snap2.ID); err != nil {
		t.Fatal(err)
	}

	var rwPayload struct{ Highlights []notesync.Highlight }
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&rwPayload)
		w.WriteHeader(http.StatusOK)
	}))
	defer rw.Close()
	srv.readwise = &notesync.Readwise{Token: "tok", Endpoint: rw.URL}

	var notionText strings.Builder
	nt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Children []map[string]any `json:"children"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		for _, block := range payload.Children {
			kind, _ := block["type"].(string)
			body, _ := block[kind].(map[string]any)
			rich, _ := body["rich_text"].([]any)
			for _, item := range rich {
				m, _ := item.(map[string]any)
				if text, ok := m["text"].(map[string]any); ok {
					if content, ok := text["content"].(string); ok {
						notionText.WriteString(content + "\n")
					}
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"page-1","url":"https://notion.so/page-1"}`))
	}))
	defer nt.Close()
	srv.notion = &notesync.Notion{Token: "tok", DatabaseID: "db", Endpoint: nt.URL + "/v1/pages"}
	vault := filepath.Join(t.TempDir(), "vault")
	srv.cfg.ObsidianExportDir = vault

	preview := func(target string) string {
		path := "/sources/episode/" + id + "/export/preview"
		if target != "" {
			path += "?target=" + target
		}
		rec := doWithCookie(srv, cookie, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("预览 %q 失败：%d %s", target, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Readwise：只推送金句、AI 要点、有效 Snip 与两类笔记；失效 Snip 单列说明。
	rwPreview := preview("readwise")
	if msg, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/readwise")); ok != "1" {
		t.Fatalf("Readwise 推送失败：%q", msg)
	}
	if len(rwPayload.Highlights) != 5 {
		t.Fatalf("Readwise 实际发送 %d 条，期望 5 条（金句+要点+有效 Snip+两类笔记）：%+v", len(rwPayload.Highlights), rwPayload.Highlights)
	}
	if !strings.Contains(rwPreview, fmt.Sprintf("将推送 %d 条高光", len(rwPayload.Highlights))) {
		t.Errorf("Readwise 预览条数与实际发送不符：\n%s", rwPreview)
	}
	var rwText strings.Builder
	for _, h := range rwPayload.Highlights {
		rwText.WriteString(h.Text + "\n")
		if !strings.Contains(rwPreview, firstLine(h.Text)) {
			t.Errorf("Readwise 预览缺少实际发送的条目 %q:\n%s", firstLine(h.Text), rwPreview)
		}
	}
	for _, want := range []string{"跳过 1 条 Snip", "快照已失效，无法读取原文", "Snip 2（0:15–0:20）"} {
		if !strings.Contains(rwPreview, want) {
			t.Errorf("Readwise 预览应说明跳过项 %q:\n%s", want, rwPreview)
		}
	}
	for _, notWant := range []string{"摘要甲", "通胀会怎样影响债券？"} {
		if strings.Contains(rwPreview, notWant) || strings.Contains(rwText.String(), notWant) {
			t.Errorf("Readwise 不应出现摘要/练习问题：%q", notWant)
		}
	}

	// Notion：摘要、金句、要点、Snip、练习问题与两类笔记都写入，并说明分块分页。
	ntPreview := preview("notion")
	if msg, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/notion")); ok != "1" {
		t.Fatalf("Notion 推送失败：%q", msg)
	}
	for _, want := range []string{
		"摘要甲", "要点甲：释义甲", "金句甲", "通胀是物价上升", "通胀会怎样影响债券？",
		"来源笔记：来源笔记：通胀是物价上升", "我的理解（非原文）：我的理解：先看工资增速",
	} {
		if !strings.Contains(notionText.String(), want) {
			t.Errorf("Notion 实际内容缺少 %q:\n%s", want, notionText.String())
		}
		if !strings.Contains(ntPreview, want) {
			t.Errorf("Notion 预览缺少实际写入的 %q:\n%s", want, ntPreview)
		}
	}
	for _, want := range []string{"1900 字", "PATCH", "每批 100 块"} {
		if !strings.Contains(ntPreview, want) {
			t.Errorf("Notion 预览应说明分块/分页 %q:\n%s", want, ntPreview)
		}
	}
	for _, notWant := range []string{"提及物与概念", "## 章节", "## 标签"} {
		if strings.Contains(ntPreview, notWant) {
			t.Errorf("Notion 预览不应出现仅 Markdown 的章节 %q", notWant)
		}
	}

	// Obsidian：预览章节与文件实际章节一致，个人内容（含失效 Snip）逐项列出。
	obPreview := preview("obsidian")
	if msg, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/obsidian")); ok != "1" {
		t.Fatalf("Obsidian 写入失败：%q", msg)
	}
	fileBody, err := os.ReadFile(filepath.Join(vault, "通胀解析.md"))
	if err != nil {
		t.Fatal(err)
	}
	md := string(fileBody)
	for _, heading := range []string{"摘要", "关键要点（AI 归纳·非原文）", "章节", "金句", "提及物与概念", "标签", "随听片段（Snip）", "练习问题（自我检验）", "AI 讲解（非原文）", "Owner 笔记"} {
		if got, want := strings.Contains(obPreview, "- ## "+heading), strings.Contains(md, "## "+heading); got != want {
			t.Errorf("Obsidian 预览章节 %q 与实际文件不一致：preview=%v file=%v", heading, got, want)
		}
	}
	// 卡片正文（摘要/要点/金句）按章节写入文件；预览只列章节，个人内容逐项列出。
	for _, want := range []string{"摘要甲", "**要点甲**：释义甲", "金句甲"} {
		if !strings.Contains(md, want) {
			t.Errorf("Obsidian 文件缺少卡片正文 %q", want)
		}
	}
	for _, want := range []string{
		"个人备注（非原文）：值得复听",
		"来源笔记：通胀是物价上升", "我的理解：先看工资增速", "练习问题：1 条",
		"快照已失效，无法读取原文", "AI 讲解块：不写入",
	} {
		if !strings.Contains(obPreview, want) {
			t.Errorf("Obsidian 预览缺少实际写入的 %q:\n%s", want, obPreview)
		}
	}
	if !strings.Contains(md, "快照已失效，无法读取原文") {
		t.Error("Obsidian 文件应保留失效 Snip 的说明")
	}

	// 非法 target：400 且文案给出可用取值；校验在读取来源之前。
	bad := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id+"/export/preview?target=markdown")
	if bad.Code != http.StatusBadRequest {
		t.Errorf("非法 target 应 400，实际 %d", bad.Code)
	}
	for _, want := range []string{"target=readwise", "target=notion", "target=obsidian"} {
		if !strings.Contains(bad.Body.String(), want) {
			t.Errorf("非法 target 文案应可操作，缺少 %q：%q", want, bad.Body.String())
		}
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/no-such/export/preview?target=markdown"); rec.Code != http.StatusBadRequest {
		t.Errorf("非法 target 应先返回 400，实际 %d", rec.Code)
	}

	// 无 target：保持原有合并输出，既有链接与测试不受影响。
	merged := preview("")
	for _, want := range []string{
		"外发预览：《通胀解析》", "目标：Readwise / Obsidian / Notion",
		"Snip 1（逐字原文）", "练习问题 1（问题原文；提示为 AI 非原文）",
		"Notion 每次新建一页，不自动更新已有页面", "Obsidian 只覆盖本来源自己的同名文件",
	} {
		if !strings.Contains(merged, want) {
			t.Errorf("无 target 的合并预览应保持兼容，缺少 %q", want)
		}
	}
}

// 快照失效的 Snip 没有原文可推送：必须计数说明，不能静默丢弃。
func TestPersonalHighlightsCountsInvalidSnapshot(t *testing.T) {
	exp := &sourceExport{
		Snips: []markdown.ExcerptBlock{
			{VerbatimText: "", Evidence: "快照已失效，无法读取原文（片段仍保留）"},
			{VerbatimText: "冻结原文", Evidence: "转录快照 v1（当前）", SnapshotID: "snap-1", StartSeconds: 7},
		},
		Notes: []markdown.OwnerNoteBlock{{Kind: "owner_reflection", Body: "我的理解", AnchorVersion: 2}},
	}
	items, skipped := personalHighlights(exp)
	if skipped != 1 || len(items) != 2 {
		t.Fatalf("skipped=%d items=%d", skipped, len(items))
	}
	if items[0].Kind != "snip" || items[0].Text != "冻结原文" || items[0].SnapshotID != "snap-1" {
		t.Errorf("有效 Snip: %+v", items[0])
	}
	if items[1].Kind != "owner_reflection" || !strings.Contains(items[1].Evidence, "v2") {
		t.Errorf("笔记证据身份: %+v", items[1])
	}
}

// Readwise 重试必须在结果文案中说明，并且 Snip 指向冻结证据。
func TestSourceExportReadwiseRetryAndEvidence(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "retry@example.com", "retry-pass-1")
	id := seedExportableEpisode(t, srv)
	snapID := seedPersonalExportMaterial(t, srv, id)

	attempts := 0
	var got struct{ Highlights []notesync.Highlight }
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusOK)
	}))
	defer rw.Close()
	srv.readwise = &notesync.Readwise{Token: "tok", Endpoint: rw.URL, MaxRetries: 1, RetryBase: time.Millisecond}

	msg, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/readwise"))
	if ok != "1" || !strings.Contains(msg, "重试 1 次") {
		t.Fatalf("重试结果应明示：%q %q", msg, ok)
	}
	if attempts != 2 {
		t.Errorf("应重试 1 次，实际请求 %d 次", attempts)
	}
	var snip *notesync.Highlight
	for i := range got.Highlights {
		if strings.Contains(got.Highlights[i].Note, "Snip 原文片段") {
			snip = &got.Highlights[i]
		}
	}
	if snip == nil {
		t.Fatalf("未推送 Snip：%+v", got.Highlights)
	}
	if snip.SourceURL != "http://localhost/evidence/"+snapID+"?t=7.0" || !strings.Contains(snip.Note, "转录快照 v1（当前）") {
		t.Errorf("Snip 证据链接/身份不符：%+v", *snip)
	}
}

// Notion 推送必须包含练习问题，并明确“每次新建页面、不自动更新”。
func TestSourceExportNotionIncludesQuestions(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "notion@example.com", "notion-pass-1")
	id := seedExportableEpisode(t, srv)
	seedPersonalExportMaterial(t, srv, id)

	var createText strings.Builder
	nt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Children []map[string]any `json:"children"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		for _, block := range payload.Children {
			kind, _ := block["type"].(string)
			body, _ := block[kind].(map[string]any)
			rich, _ := body["rich_text"].([]any)
			for _, item := range rich {
				m, _ := item.(map[string]any)
				if text, ok := m["text"].(map[string]any); ok {
					if content, ok := text["content"].(string); ok {
						createText.WriteString(content + "\n")
					}
				}
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"page-1","url":"https://notion.so/page-1"}`))
	}))
	defer nt.Close()
	srv.notion = &notesync.Notion{Token: "tok", DatabaseID: "db", Endpoint: nt.URL + "/v1/pages"}

	msg, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/notion"))
	if ok != "1" || !strings.Contains(msg, "不自动更新已有页面") || !strings.Contains(msg, "https://notion.so/page-1") {
		t.Fatalf("Notion 结果应明示新建页面：%q %q", msg, ok)
	}
	for _, want := range []string{"练习问题（问题原文；提示为 AI）", "通胀会怎样影响债券？", "我的理解（非原文）", "随听片段（Snip·逐字原文）"} {
		if !strings.Contains(createText.String(), want) {
			t.Errorf("Notion 内容缺少 %q:\n%s", want, createText.String())
		}
	}
}

// 旧卡载荷（缺字段）可导出；导出过程不写入数据库，也不改变当前版本（对备份无新增影响）。
func TestSourceExportLegacyCardAndNoDataMutation(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "legacy@example.com", "legacy-pass-1")
	id := seedExportableEpisode(t, srv)
	ctx := context.Background()
	count := func(table string) int {
		var n int
		if err := srv.store.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tables := []string{"artifact_versions", "learning_excerpts", "owner_notes", "review_questions", "source_snapshots"}
	before := map[string]int{}
	for _, tb := range tables {
		before[tb] = count(tb)
	}
	currentIDs := func() string {
		var ids strings.Builder
		for _, kind := range []store.ArtifactKind{store.KindKnowledgeCard, store.KindTranscript} {
			var versionID string
			var version int
			if err := srv.store.DB.QueryRowContext(ctx, `SELECT id, version FROM artifact_versions WHERE source_type='episode' AND source_id=? AND kind=? ORDER BY version DESC LIMIT 1`, id, kind).Scan(&versionID, &version); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&ids, "%s:v%d;", versionID, version)
		}
		return ids.String()
	}
	versionBefore := currentIDs()
	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE artifact_versions SET payload='{"title":"旧卡","summary":{"text":"旧摘要"}}' WHERE kind=? AND source_id=?`, store.KindKnowledgeCard, id); err != nil {
		t.Fatal(err)
	}
	rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id+"/download")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "旧卡") {
		t.Fatalf("旧卡导出失败: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doWithCookie(srv, cookie, http.MethodGet, "/sources/episode/"+id+"/export/preview"); rec.Code != http.StatusOK {
		t.Fatalf("旧卡预览失败: %d", rec.Code)
	}
	srv.cfg.ObsidianExportDir = filepath.Join(t.TempDir(), "vault")
	if _, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/obsidian")); ok != "1" {
		t.Fatal("旧卡应可写入 Obsidian")
	}
	nt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"page-1","url":"https://notion.so/page-1"}`))
	}))
	defer nt.Close()
	srv.notion = &notesync.Notion{Token: "tok", DatabaseID: "db", Endpoint: nt.URL + "/v1/pages"}
	if _, ok := exportMsg(t, exportPost(t, srv, cookie, "/sources/episode/"+id+"/export/notion")); ok != "1" {
		t.Fatal("旧卡应可推送 Notion")
	}
	for _, tb := range tables {
		if got := count(tb); got != before[tb] {
			t.Errorf("导出不应写入 %s：%d → %d", tb, before[tb], got)
		}
	}
	if after := currentIDs(); after != versionBefore {
		t.Errorf("导出不应改变当前版本：%q → %q", versionBefore, after)
	}
}
