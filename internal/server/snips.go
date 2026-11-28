package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/woyin/orangecast/internal/auth"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/store"
)

// snipView 是片段页的一行：来源、时间范围、逐字原文、个人备注/标签与操作入口。
type snipView struct {
	ID, SourceType, SourceID, Title, Text, Note, TagsCSV string
	Tags                                                 []string
	Link, ClipURL, WavURL, Range, Created, CitationsJSON string
	SegmentCount                                         int
	SnapshotVersion                                      int
	Calibrations                                         []snipCalibrationView
	// DraftNote/DraftTagsCSV 是保存失败时保留在页面上的 Owner 草稿；
	// DraftError 说明失败原因，草稿不会因为一次保存失败而丢失。
	DraftNote    string
	DraftTagsCSV string
	DraftError   string
}

// snipCalibrationView 是一条 AI 边界校准建议的展示形态。
// 建议与现有区间分开显示，页面明确标注"未采用不会改变片段"。
type snipCalibrationView struct {
	ID, Status, Rationale, Provider, Model string
	BaseRange, ProposedRange               string
	ProposedSegmentCount                   int
}

// handleSnips 列出一键保存的片段。片段即 learning_excerpts：创建时冻结了真实音频区间。
func (srv *Server) handleSnips(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	srv.renderSnipsPage(w, r, nil, "", http.StatusOK)
}

// snipDraft 是保存失败时保留的 Owner 草稿（只存在于本次响应，不写库）。
type snipDraft struct{ ID, Note, TagsCSV string }

// renderSnipsPage 渲染一页筛选结果；保存失败时直接回填到被编辑的片段。
func (srv *Server) renderSnipsPage(w http.ResponseWriter, r *http.Request, draft *snipDraft, pageError string, status int) {
	const perPage = 50
	page := pageParam(r)
	query := snipFilters(r)
	filterTag, filterNote := query.Get("tag"), query.Get("q")
	var list []store.ExcerptListing
	var err error
	if draft == nil {
		list, err = srv.store.SearchLearningExcerpts(r.Context(), filterTag, filterNote, perPage+1, min(page-1, math.MaxInt/perPage)*perPage)
	} else {
		list, err = srv.store.LearningExcerptListing(r.Context(), draft.ID)
	}
	if err != nil {
		http.Error(w, "读取片段失败", http.StatusInternalServerError)
		return
	}
	tagOptions, err := srv.store.LearningExcerptTags(r.Context())
	if err != nil {
		http.Error(w, "读取片段标签失败", http.StatusInternalServerError)
		return
	}
	var previous, next string
	if len(list) > perPage {
		list = list[:perPage]
		query.Set("page", strconv.Itoa(page+1))
		next = "/snips?" + query.Encode()
	}
	if draft == nil && page > 1 {
		query.Set("page", strconv.Itoa(page-1))
		previous = "/snips?" + query.Encode()
	}
	segText := map[string]map[string]string{}
	views := make([]snipView, 0, len(list))
	for _, e := range list {
		texts, ok := segText[e.SnapshotID]
		if !ok {
			texts = map[string]string{}
			if _, segs, _, err := srv.store.SnapshotContent(r.Context(), e.SnapshotID); err == nil {
				for _, s := range segs {
					texts[s.ID] = s.Text
				}
			}
			segText[e.SnapshotID] = texts
		}
		var parts []string
		for _, id := range e.SegmentIDs {
			if t := strings.TrimSpace(texts[id]); t != "" {
				parts = append(parts, t)
			}
		}
		title := e.SourceTitle
		if title == "" {
			title = "（来源已删除）"
		}
		citesBytes, _ := json.Marshal(e.SegmentIDs)
		views = append(views, snipView{
			ID: e.ID, SourceType: string(e.SourceType), SourceID: e.SourceID,
			Title: title, Text: strings.Join(parts, " "),
			Note: e.Note, Tags: e.Tags, TagsCSV: strings.Join(e.Tags, ", "),
			Created:         e.CreatedAt,
			Link:            fmt.Sprintf("/sources/%s/%s?t=%.1f", e.SourceType, e.SourceID, e.StartSeconds),
			ClipURL:         "/api/clip/excerpt/" + e.ID,
			WavURL:          "/api/clip/excerpt/" + e.ID + "?format=wav",
			Range:           clock(e.StartSeconds) + " – " + clock(e.EndSeconds),
			CitationsJSON:   string(citesBytes),
			SegmentCount:    len(e.SegmentIDs),
			SnapshotVersion: e.SnapshotVersion,
		})
		// 校准建议是可选动作的结果；读取失败不应让整个列表失败，
		// 但建议本身必须显式可见，不能静默隐藏。
		if cals, cerr := srv.store.ListBoundaryCalibrations(r.Context(), e.ID, 5); cerr == nil {
			for _, cal := range cals {
				views[len(views)-1].Calibrations = append(views[len(views)-1].Calibrations, snipCalibrationView{
					ID: cal.ID, Status: calStatusLabel(cal.Status), Rationale: cal.Rationale,
					Provider: cal.Provider, Model: cal.Model,
					BaseRange:            clock(cal.BaseStartSeconds) + " – " + clock(cal.BaseEndSeconds),
					ProposedRange:        clock(cal.ProposedStartSeconds) + " – " + clock(cal.ProposedEndSeconds),
					ProposedSegmentCount: len(cal.ProposedSegmentIDs),
				})
			}
		}
	}
	if draft != nil && len(views) > 0 {
		views[0].DraftNote = draft.Note
		views[0].DraftTagsCSV = draft.TagsCSV
		views[0].DraftError = pageError
	}
	query = snipFilters(r)
	if status == 0 {
		status = http.StatusOK
	}
	if status != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
	}
	_ = srv.tmpl.RenderView(w, r, "snips.html", map[string]any{
		"Snips":      views,
		"Tags":       tagOptions,
		"FilterTag":  filterTag,
		"FilterNote": filterNote,
		"Previous":   previous,
		"Next":       next,
		"Action":     "/snips/action?" + query.Encode(),
		"Draft":      draft,
		"Msg":        strings.TrimSpace(r.URL.Query().Get("msg")),
		"PageError":  pageError,
		"CSRF":       auth.CSRFValue(r),
	})
}

func snipFilters(r *http.Request) url.Values {
	query := url.Values{}
	for _, key := range []string{"tag", "q"} {
		if value := strings.TrimSpace(r.URL.Query().Get(key)); value != "" {
			query.Set(key, value)
		}
	}
	if page := pageParam(r); page > 1 {
		query.Set("page", strconv.Itoa(page))
	}
	return query
}

func (srv *Server) handleSnipAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	id := strings.TrimSpace(r.FormValue("id"))
	action := strings.TrimSpace(r.FormValue("action"))
	back := func(msg string) {
		query := snipFilters(r)
		query.Set("msg", msg)
		http.Redirect(w, r, "/snips?"+query.Encode(), http.StatusSeeOther)
	}
	switch action {
	case "delete":
		if err := srv.store.DeleteLearningExcerpt(r.Context(), id); err != nil {
			http.Error(w, "删除片段失败："+err.Error(), http.StatusBadRequest)
			return
		}
		back("片段已删除")
	case "expand_start", "shrink_start", "expand_end", "shrink_end":
		updated, err := srv.store.AdjustLearningExcerptWindow(r.Context(), id, action)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrConflict) {
				status = http.StatusConflict
			}
			http.Error(w, "调整片段边界失败："+err.Error(), status)
			return
		}
		back(fmt.Sprintf("已更新片段区间：%s – %s", clock(updated.StartSeconds), clock(updated.EndSeconds)))
	case "meta":
		var tags []string
		for _, part := range strings.Split(r.FormValue("tags"), ",") {
			if t := strings.TrimSpace(part); t != "" {
				tags = append(tags, t)
			}
		}
		note := strings.TrimSpace(r.FormValue("note"))
		if _, err := srv.store.UpdateLearningExcerptMeta(r.Context(), id, note, tags); err != nil {
			// 保存失败时把刚写下的备注与标签回填到页面：草稿不丢，Owner 可修正后重试。
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrConflict) {
				status = http.StatusConflict
			}
			srv.renderSnipsPage(w, r, &snipDraft{ID: id, Note: note, TagsCSV: r.FormValue("tags")},
				"保存片段备注失败："+err.Error()+"；你写下的内容仍保留在下面，可直接重试。", status)
			return
		}
		back("已保存片段备注与标签")
	case "enroll_review":
		if _, err := srv.store.EnrollExcerptInReview(r.Context(), id, srv.reviewNow()); err != nil {
			http.Error(w, "加入每日回顾失败："+err.Error(), http.StatusBadRequest)
			return
		}
		back("已将该片段加入每日短回顾")
	case "calibrate", "adopt", "dismiss":
		srv.handleSnipCalibrate(w, r, action, id, strings.TrimSpace(r.FormValue("calibration_id")), back)
	case "promote_candidate":
		ex, err := srv.store.GetLearningExcerpt(r.Context(), id)
		if err != nil {
			http.Error(w, "片段不存在", http.StatusNotFound)
			return
		}
		content := strings.TrimSpace(r.FormValue("content"))
		if content == "" {
			content = strings.TrimSpace(ex.Note)
		}
		cites, _ := json.Marshal(ex.SegmentIDs)
		if _, err := srv.store.CreateMaterialCandidate(r.Context(), models.MaterialCandidate{
			SourceType:    string(ex.SourceType),
			SourceID:      ex.SourceID,
			OriginKind:    "owner_note",
			Content:       content,
			CitationsJSON: string(cites),
		}); err != nil {
			http.Error(w, "提升为可写素材候选失败："+err.Error(), http.StatusBadRequest)
			return
		}
		back("已提交为可写素材候选，可在来源页确认提升")
	default:
		http.Error(w, "未知动作", http.StatusBadRequest)
	}
}

// calStatusLabel 把校准状态翻译为 Owner 能直接读的中文。
func calStatusLabel(status string) string {
	switch status {
	case "proposed":
		return "待采用"
	case "adopted":
		return "已采用"
	case "dismissed":
		return "已丢弃"
	default:
		return status
	}
}

func clock(sec float64) string {
	s := int(sec)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
