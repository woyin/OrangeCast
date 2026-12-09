package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/notesync"
)

func TestWeeklyExportPreviewDownloadAndSync(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "weekly@example.com", "weekly-test-password")
	id := seedExportableEpisode(t, srv)
	snapshot := seedPersonalExportMaterial(t, srv, id)
	srv.cfg.PublicURL = "https://pod.example"
	profile, err := srv.store.CreateEditorialProfile(t.Context(), models.EditorialProfile{Name: "周报测试"})
	if err != nil {
		t.Fatal(err)
	}
	for _, article := range []struct{ id, title, status, timestamp string }{
		{"reviewed", "通过审校的测试文章", "ready", "datetime('now')"},
		{"draft", "待审草稿", "needs_review", "datetime('now')"},
		{"old", "过期文章", "ready", "datetime('now','-10 days')"},
	} {
		_, err := srv.store.DB.ExecContext(t.Context(), `INSERT INTO knowledge_articles(id,profile_id,input_hash,input_json,title,status,provider,model,created_at,updated_at)
			VALUES(?,?,?,'{}',?,?,'test','test',`+article.timestamp+`,`+article.timestamp+`)`, article.id, profile.ID, article.id, article.title, article.status)
		if err != nil {
			t.Fatal(err)
		}
	}

	if _, err := srv.store.DB.ExecContext(t.Context(), `INSERT INTO knowledge_article_revisions
		(article_id,revision,title,input_json,blocks_json,content_hash,origin,provider,model,prompt_version)
		VALUES ('reviewed',1,'通过审校的测试文章','{}','[]','hash','generated','test','test','1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB.ExecContext(t.Context(), `UPDATE knowledge_articles SET passed_revision=1,title='未审校的修订标题',
		created_at=datetime('now','-14 days') WHERE id='reviewed'`); err != nil {
		t.Fatal(err)
	}

	// An older article with a freshly reviewed revision must survive the store list limit.
	if _, err := srv.store.DB.ExecContext(t.Context(), `WITH RECURSIVE numbers(n) AS (
		SELECT 1 UNION ALL SELECT n+1 FROM numbers WHERE n<100
	) INSERT INTO knowledge_articles(id,profile_id,input_hash,input_json,title,status,provider,model)
		SELECT 'draft-'||n, ?, 'draft-'||n, '{}', '批次草稿', 'needs_review', 'test', 'test' FROM numbers`, profile.ID); err != nil {
		t.Fatal(err)
	}

	vault := t.TempDir()
	var readwiseBody struct{ Highlights []notesync.Highlight }
	var notionBody map[string]any
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&readwiseBody); err != nil {
			t.Error(err)
		}
	}))
	defer rw.Close()
	notion := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&notionBody); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"id":"weekly","url":"https://notion.example/weekly"}`))
	}))
	defer notion.Close()

	anonymous := httptest.NewRecorder()
	srv.Router().ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, weeklyExportPath, nil))
	if anonymous.Code != http.StatusSeeOther {
		t.Fatalf("anonymous preview: %d", anonymous.Code)
	}
	for _, value := range []string{"0", "91", "bad"} {
		if rec := doWithCookie(srv, cookie, http.MethodGet, weeklyExportPath+"?days="+value); rec.Code != http.StatusBadRequest {
			t.Errorf("days=%s: %d", value, rec.Code)
		}
	}
	preview := doWithCookie(srv, cookie, http.MethodGet, weeklyExportPath+"?days=7")
	body := preview.Body.String()
	if preview.Code != http.StatusOK || !strings.Contains(body, `id="weekly-markdown"`) || !strings.Contains(body, `format=markdown`) {
		t.Fatalf("preview status %d: %s", preview.Code, body)
	}
	for _, want := range []string{"https://pod.example/evidence/" + snapshot + "?t=7.0", "我的理解：先看工资增速", "通过审校的测试文章", "/knowledge-articles/reviewed?revision=1"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview missing %q", want)
		}
	}
	if strings.Contains(body, "未审校的修订标题") || strings.Contains(body, "待审草稿") || strings.Contains(body, "过期文章") || readwiseBody.Highlights != nil || notionBody != nil {
		t.Fatal("preview included excluded material or caused external writes")
	}
	download := doWithCookie(srv, cookie, http.MethodGet, weeklyExportPath+"?format=markdown")
	if download.Code != http.StatusOK || download.Header().Get("Content-Type") != "text/markdown; charset=utf-8" || !strings.Contains(download.Header().Get("Content-Disposition"), ".md\"") || !strings.Contains(download.Body.String(), "> 通胀是物价上升") {
		t.Fatalf("download: %d %v %q", download.Code, download.Header(), download.Body.String())
	}

	field := func(name string) string {
		t.Helper()
		m := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatalf("preview missing field %s", name)
		}
		return m[1]
	}
	csrf, generatedAt, hash := field("_csrf"), field("generated_at"), field("preview_hash")
	post := func(target, token, previewHash string) *httptest.ResponseRecorder {
		t.Helper()
		data := url.Values{"target": {target}, "_csrf": {token}, "days": {"7"}, "generated_at": {generatedAt}, "preview_hash": {previewHash}}
		req := httptest.NewRequest(http.MethodPost, weeklyExportPath+"/sync", strings.NewReader(data.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		req.AddCookie(&http.Cookie{Name: "cwp_csrf", Value: csrf})
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	if rec := post("obsidian", "", hash); rec.Code != http.StatusForbidden {
		t.Errorf("missing CSRF: %d", rec.Code)
	}
	for _, target := range []string{"unknown", "obsidian", "readwise", "notion"} {
		if rec := post(target, csrf, hash); rec.Code != http.StatusBadRequest {
			t.Errorf("invalid or unconfigured %s: %d", target, rec.Code)
		}
	}
	srv.cfg.ObsidianExportDir = vault
	srv.readwise = &notesync.Readwise{Token: "test", Endpoint: rw.URL}
	srv.notion = &notesync.Notion{Token: "test", DatabaseID: "test-db", Endpoint: notion.URL}
	if rec := post("obsidian", csrf, ""); rec.Code != http.StatusBadRequest {
		t.Errorf("missing preview: %d", rec.Code)
	}
	for _, target := range []string{"obsidian", "readwise", "notion"} {
		if rec := post(target, csrf, hash); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "sync_msg=") {
			t.Fatalf("sync %s: %d %q", target, rec.Code, rec.Body.String())
		}
	}
	files, err := os.ReadDir(vault)
	if err != nil || len(files) != 1 {
		t.Fatalf("vault: %v, %v", files, err)
	}
	markdown, err := os.ReadFile(filepath.Join(vault, files[0].Name()))
	if err != nil || !strings.Contains(string(markdown), "## 个人理解与反思") {
		t.Fatalf("Obsidian content: %q, %v", markdown, err)
	}
	if got := readwiseBody.Highlights; len(got) != 3 || got[0].Text != "通胀是物价上升" || !strings.Contains(got[1].Note, "非原文") {
		t.Errorf("Readwise highlights: %+v", got)
	}
	if _, err := srv.store.DB.ExecContext(t.Context(), `UPDATE owner_notes SET content='预览后的修改' WHERE source_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if rec := post("obsidian", csrf, hash); rec.Code != http.StatusConflict {
		t.Errorf("stale preview: %d", rec.Code)
	}
	payload, err := json.Marshal(notionBody)
	if err != nil || !strings.Contains(string(payload), "通过审校的测试文章") || !strings.Contains(string(payload), "个人理解与反思") {
		t.Errorf("Notion payload: %s, %v", payload, err)
	}
}
