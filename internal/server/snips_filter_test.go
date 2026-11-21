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

	// 备注关键词筛选：只出现命中的那条。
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
}
