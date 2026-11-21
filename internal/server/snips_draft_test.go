package server

import (
	"net/http"
	"strings"
	"testing"
)

// TestSnipMetaFailureKeepsDraft 证明片段备注保存失败时，Owner 刚写下的内容
// 仍显示在页面上（草稿不丢），并且页面返回失败状态码而不是假装成功。
func TestSnipMetaFailureKeepsDraft(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-draft@example.com", "password123")
	_, snap := seedSnipSource(t, srv)
	ex, err := srv.store.CreateLearningExcerpt(t.Context(), snap.ID, []string{"seg-0002"})
	if err != nil {
		t.Fatal(err)
	}
	// 用一个只读数据库触发保存失败，模拟写入被拒绝。
	if _, err := srv.store.DB.ExecContext(t.Context(), `CREATE TRIGGER block_snip_note BEFORE UPDATE OF note ON learning_excerpts BEGIN SELECT RAISE(ABORT,'note locked'); END`); err != nil {
		t.Fatal(err)
	}
	rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=meta&note=还没保存的想法&tags=草稿,保留")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("保存失败应返回 400，实际 %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"还没保存的想法", "草稿,保留", "仍保留在下面"} {
		if !strings.Contains(body, want) {
			t.Errorf("失败页面应保留草稿 %q", want)
		}
	}
	// 草稿只存在于本次响应，不写入数据库。
	got, err := srv.store.GetLearningExcerpt(t.Context(), ex.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Note != "" || len(got.Tags) != 0 {
		t.Fatalf("失败不应写入备注或标签: %+v", got)
	}
}
