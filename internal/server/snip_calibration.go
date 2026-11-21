// snip_calibration.go Snip 边界的可选 AI 校准（显式动作）。
//
// 边界校准只在 Owner 明确点击时执行，且只产生"建议"。建议使用当前冻结快照里
// 真实的候选 Segment，不新造时间；建议通过既有编辑预算门禁与用量记账，
// 只有 Owner 再点"采用"时才由 store 层改写区间。整条路径不写回任何来源文本。
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// snipCalibrationPromptVersion 固定校准请求的提示版本，便于审计与复现。
const snipCalibrationPromptVersion = "snip-boundary-calibration-v1"

// snipCalibrationCandidates 返回建议可用的真实候选 Segment：
// 现有窗口两侧各若干句，加上窗口本身。候选 ID 全部来自冻结快照。
func snipCalibrationCandidates(segs []provider.Segment, segmentIDs []string) []provider.Segment {
	first, last, err := snipWindowIndexes(segmentIDs, segs)
	if err != nil {
		return nil
	}
	const side = 2
	from, to := first-side, last+side
	if from < 0 {
		from = 0
	}
	if to > len(segs)-1 {
		to = len(segs) - 1
	}
	return segs[from : to+1]
}

// snipWindowIndexes 定位片段窗口；片段与快照不一致时返回错误。
func snipWindowIndexes(segmentIDs []string, segs []provider.Segment) (int, int, error) {
	if len(segmentIDs) == 0 || len(segs) == 0 {
		return 0, 0, store.ErrSnapshotInvalidated
	}
	first := -1
	for i, seg := range segs {
		if seg.ID == segmentIDs[0] {
			first = i
			break
		}
	}
	if first < 0 || first+len(segmentIDs) > len(segs) {
		return 0, 0, store.ErrSnapshotInvalidated
	}
	for i, id := range segmentIDs {
		if segs[first+i].ID != id {
			return 0, 0, store.ErrSnapshotInvalidated
		}
	}
	return first, first + len(segmentIDs) - 1, nil
}

// parseCalibrationAnswer 从模型回答里取出被引用的 Segment ID。
// 只接受候选集合内真实存在的 ID；模型编造的 ID 一律丢弃。
func parseCalibrationAnswer(answer string, candidates []provider.Segment) []string {
	known := make(map[string]bool, len(candidates))
	order := make(map[string]int, len(candidates))
	for i, seg := range candidates {
		known[seg.ID] = true
		order[seg.ID] = i
	}
	var picked []string
	seen := map[string]bool{}
	for _, field := range strings.FieldsFunc(answer, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_')
	}) {
		if known[field] && !seen[field] {
			seen[field] = true
			picked = append(picked, field)
		}
	}
	if len(picked) == 0 {
		return nil
	}
	// 按快照顺序排列，保证结果是连续区间。
	for i := 1; i < len(picked); i++ {
		for j := i; j > 0 && order[picked[j]] < order[picked[j-1]]; j-- {
			picked[j], picked[j-1] = picked[j-1], picked[j]
		}
	}
	for i := 1; i < len(picked); i++ {
		if order[picked[i]] != order[picked[i-1]]+1 {
			return nil // 不连续的建议不接受
		}
	}
	return picked
}

// calibrateSnipBoundary 执行一次显式 AI 边界校准建议。
// 返回的建议尚未生效；调用方只在 Owner 明确采用时才改写区间。
func (srv *Server) calibrateSnipBoundary(ctx context.Context, excerptID string) (*models.BoundaryCalibration, error) {
	ex, err := srv.store.GetLearningExcerpt(ctx, excerptID)
	if err != nil {
		return nil, err
	}
	// 来源撤回或原音变更后不再产生新建议。
	if _, err = srv.store.CheckLearningExcerpt(ctx, ex); err != nil {
		return nil, err
	}
	_, segs, _, err := srv.store.SnapshotContent(ctx, ex.SnapshotID)
	if err != nil {
		return nil, err
	}
	candidates := snipCalibrationCandidates(segs, ex.SegmentIDs)
	if len(candidates) < 2 {
		return nil, fmt.Errorf("%w: 该片段附近没有可调整的相邻句子", store.ErrInvalidEditorialState)
	}
	st, err := srv.store.GetSettings(ctx)
	if err != nil {
		return nil, err
	}
	cfg := taskConfigFrom(st.QAProvider, st.QAModel)
	providerName := cfg.Provider
	model := provider.EffectiveModel(providerName, cfg.Model, "analyze")
	// 已有授权机制：来源的模型数据策略必须允许发给这个 Provider。
	allowed, err := srv.store.CanSendSourceToProvider(ctx, ex.SourceType, ex.SourceID, providerName)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fmt.Errorf("%w: 该来源不允许发送给 %s", store.ErrInvalidEditorialState, providerName)
	}
	// 已有预算机制：设了编辑预算就必须先过门禁。
	profile, err := srv.store.EnsureDefaultEditorialProfile(ctx)
	if err != nil {
		return nil, err
	}
	if err = srv.checkEditorialBudget(ctx, profile.ID, nil, providerName, model); err != nil {
		return nil, err
	}
	bundle, err := srv.bundleFor(cfg)
	if err != nil {
		return nil, err
	}
	if bundle.QA == nil {
		return nil, fmt.Errorf("%w: 问答模型不可用", store.ErrInvalidEditorialState)
	}
	question := fmt.Sprintf("当前片段覆盖 %s 到 %s。请只从给定候选中选择一段连续的句子作为更合适的片段边界，并用候选 ID 逐字列出。", clock(ex.StartSeconds), clock(ex.EndSeconds))
	res, err := bundle.QA.Answer(question, candidates)
	if err != nil {
		return nil, fmt.Errorf("边界校准模型调用失败: %w", err)
	}
	if res == nil {
		return nil, fmt.Errorf("%w: 模型没有返回建议", store.ErrInvalidEditorialState)
	}
	proposed := parseCalibrationAnswer(res.Answer, candidates)
	if len(proposed) == 0 {
		for _, src := range res.Sources {
			if id := strings.TrimSpace(src.SegmentID); id != "" {
				proposed = append(proposed, id)
			}
		}
		proposed = filterCandidateIDs(proposed, candidates)
	}
	if len(proposed) == 0 {
		return nil, fmt.Errorf("%w: 模型没有引用任何候选句子，未产生建议", store.ErrInvalidEditorialState)
	}
	// QAProvider 契约不返回用量，因此费用记为未知（nil），不显示为免费。
	return srv.store.CreateBoundaryCalibration(ctx, store.BoundaryCalibrationCommand{
		ExcerptID:        ex.ID,
		ProposedSegments: proposed,
		Rationale:        strings.TrimSpace(res.Answer),
		Provider:         providerName,
		Model:            model,
	})
}

// filterCandidateIDs 只保留候选集合内真实存在的 ID，并按快照顺序去重。
func filterCandidateIDs(ids []string, candidates []provider.Segment) []string {
	order := map[string]int{}
	for i, seg := range candidates {
		order[seg.ID] = i
	}
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		if _, ok := order[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && order[out[j]] < order[out[j-1]]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// handleSnipCalibrate 处理显式的边界校准动作：calibrate 只产生建议，
// adopt 由 Owner 明确采用才改写区间，dismiss 丢弃建议。
func (srv *Server) handleSnipCalibrate(w http.ResponseWriter, r *http.Request, action, excerptID, calibrationID string, back func(string)) {
	ctx := r.Context()
	switch action {
	case "calibrate":
		cal, err := srv.calibrateSnipBoundary(ctx, excerptID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrSnapshotInvalidated) {
				status = http.StatusConflict
			}
			http.Error(w, "AI 边界校准失败："+err.Error(), status)
			return
		}
		back(fmt.Sprintf("已生成校准建议（%s – %s），区间尚未改变；确认后再点“采用”。",
			clock(cal.ProposedStartSeconds), clock(cal.ProposedEndSeconds)))
	case "adopt":
		updated, err := srv.store.AdoptBoundaryCalibration(ctx, calibrationID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrSnapshotInvalidated) {
				status = http.StatusConflict
			}
			http.Error(w, "采用校准建议失败："+err.Error(), status)
			return
		}
		back(fmt.Sprintf("已采用校准建议，片段区间现为 %s – %s", clock(updated.StartSeconds), clock(updated.EndSeconds)))
	case "dismiss":
		if err := srv.store.DismissBoundaryCalibration(ctx, calibrationID); err != nil {
			http.Error(w, "丢弃校准建议失败："+err.Error(), http.StatusBadRequest)
			return
		}
		back("已丢弃校准建议，片段区间未改变")
	default:
		http.Error(w, "未知动作", http.StatusBadRequest)
	}
}
