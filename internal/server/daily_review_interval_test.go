package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/store"
)

// TestDailyReviewScheduleShowsVersionedInterval 证明每日回顾的安排列表显示
// 规则版本与到期时间，历史提醒按原值显示、不被重算。
func TestDailyReviewScheduleShowsVersionedInterval(t *testing.T) {
	srv := newTestServer(t)
	cookie := claimOwnerAndLogin(t, srv, "snip-interval@example.com", "password123")
	_, snap := seedSnipSource(t, srv)
	ex, err := srv.store.CreateLearningExcerpt(t.Context(), snap.ID, []string{"seg-0002"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := postForm(t, srv, cookie, "/snips/action", "id="+ex.ID+"&action=enroll_review"); rec.Code != http.StatusSeeOther {
		t.Fatalf("入榜失败: %d %s", rec.Code, rec.Body.String())
	}
	body := doWithCookie(srv, cookie, http.MethodGet, "/review/daily").Body.String()
	// 新安排按当前规则版本建（0097 起为 v2）；历史安排保留原版本由 store 层测试覆盖。
	for _, want := range []string{"间隔规则 " + store.ReviewRuleVersion, "UTC到期", "连胜"} {
		if !strings.Contains(body, want) {
			t.Errorf("每日回顾应含 %q", want)
		}
	}
}
