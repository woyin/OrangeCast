package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestSnipFiltersByNoteAndTag 证明片段页能按备注关键词与标签筛选，
// 两种筛选可叠加，且不会把其他片段带出来。
func TestSnipFiltersByNoteAndTag(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-filter@example.com", "password123")
	_, snap := seedSnipSource(t, srv)
	ctx := t.Context()
	first, err := srv.store.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0001"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := srv.store.CreateLearningExcerpt(ctx, snap.ID, []string{"seg-0004"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = srv.store.UpdateLearningExcerptMeta(ctx, first.ID, "关于复利的关键想法", []string{"思维"}); err != nil {
		t.Fatal(err)
	}
	if _, err = srv.store.UpdateLearningExcerptMeta(ctx, second.ID, "关于习惯的笔记", []string{"习惯"}); err != nil {
		t.Fatal(err)
	}

	if _, err := srv.store.DB.ExecContext(ctx, `UPDATE learning_excerpts SET created_at='2000-01-01' WHERE id IN (?,?)`, first.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.DB.ExecContext(ctx, `WITH RECURSIVE newer(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM newer WHERE n<201)
		INSERT INTO learning_excerpts (id,source_type,source_id,snapshot_id,audio_sha256,segment_ids_json,start_seconds,end_seconds,created_at,note)
		SELECT 'newer-'||n,source_type,source_id,snapshot_id,audio_sha256,segment_ids_json,n/100.0,10+n/100.0,'2026-01-01','Résumé'
		FROM learning_excerpts CROSS JOIN newer WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}

	// 备注关键词筛选：必须覆盖 200 条较新的片段之外的记录。
	body := doWithCookie(srv, cookie, http.MethodGet, "/snips?q="+url.QueryEscape("复利")).Body.String()
	if !strings.Contains(body, "关于复利的关键想法") || strings.Contains(body, "关于习惯的笔记") {
		t.Errorf("备注筛选结果不符: %s", body)
	}
	// 标签与备注叠加筛选：标签不匹配时为空。
	body = doWithCookie(srv, cookie, http.MethodGet, "/snips?tag="+url.QueryEscape("习惯")+"&q="+url.QueryEscape("复利")).Body.String()
	if strings.Contains(body, "关于复利的关键想法") || strings.Contains(body, "关于习惯的笔记") {
		t.Errorf("叠加筛选结果不符: %s", body)
	}
	// 标签筛选单独使用时仍生效。
	body = doWithCookie(srv, cookie, http.MethodGet, "/snips?tag="+url.QueryEscape("习惯")).Body.String()
	if !strings.Contains(body, "关于习惯的笔记") || strings.Contains(body, "关于复利的关键想法") {
		t.Errorf("标签筛选结果不符: %s", body)
	}

	firstPage := doWithCookie(srv, cookie, http.MethodGet, "/snips?q=RÉSUMÉ").Body.String()
	secondPage := doWithCookie(srv, cookie, http.MethodGet, "/snips?page=2&q=RÉSUMÉ").Body.String()
	if strings.Count(firstPage, `class="panel snip"`) != 50 || !strings.Contains(firstPage, "下一页") || !strings.Contains(firstPage, "#思维") {
		t.Error("首页应按大小写不敏感的备注筛选并分页，仍列出较旧的标签")
	}
	if strings.Count(secondPage, `class="panel snip"`) != 50 || !strings.Contains(secondPage, "上一页") || strings.Contains(secondPage, `id="snip-newer-201"`) {
		t.Error("第二页应保存备注筛选条件并返回不同片段")
	}
}
