package server

import (
	"net/http"
	"net/url"
	"strings"
)

// handleReviewEnroll 处理“加入每日回顾”的显式动作。
//
// 该处理器只做参数归一与重定向；是否真正入榜、是否幂等，由 store 层的
// EnrollPracticeQuestionInReview / EnrollExcerptInReview 决定。处理器本身不调用
// 任何模型，因此“随听片段或练习题加入每日回顾”是零调用路径。
func (srv *Server) handleReviewEnroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	now := srv.reviewNow()
	back := strings.TrimSpace(r.FormValue("redirect"))

	if qid := strings.TrimSpace(r.FormValue("question_id")); qid != "" {
		if _, err := srv.store.EnrollPracticeQuestionInReview(r.Context(), qid, now); err != nil {
			http.Error(w, "加入每日回顾失败："+err.Error(), http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, reviewEnrollRedirect(back, "/practice", ""), http.StatusSeeOther)
		return
	}
	if eid := strings.TrimSpace(r.FormValue("excerpt_id")); eid != "" {
		if _, err := srv.store.EnrollExcerptInReview(r.Context(), eid, now); err != nil {
			http.Error(w, "加入每日回顾失败："+err.Error(), http.StatusBadRequest)
			return
		}
		msg := "已加入每日短回顾，可前往“每日回顾”作答"
		http.Redirect(w, r, reviewEnrollRedirect(back, "/snips", msg), http.StatusSeeOther)
		return
	}
	http.Error(w, "缺少练习问题或片段标识", http.StatusBadRequest)
}

// reviewEnrollRedirect 在站内入口保留查询参数和原文锚点。
func reviewEnrollRedirect(raw, fallback, message string) string {
	target, err := url.Parse(raw)
	if err != nil || target.IsAbs() || target.Host != "" || !strings.HasPrefix(target.Path, "/") ||
		strings.HasPrefix(target.Path, "//") || strings.Contains(target.Path, `\`) {
		target = &url.URL{Path: fallback}
	}
	query := target.Query()
	query.Set("enrolled", "1")
	if message != "" {
		query.Set("msg", message)
	}
	target.RawQuery = query.Encode()
	return target.String()
}
