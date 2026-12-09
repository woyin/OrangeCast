package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// LibraryTools 返回只读的资料库工具：检索、读取来源摘要、列出片段。
// 所有工具只读本地库，不调用任何外部模型，也不写数据。
func LibraryTools(s *store.Store, publicURL string) []Tool {
	h := libraryToolHandlers{store: s, baseURL: strings.TrimSuffix(publicURL, "/")}
	return []Tool{
		h.searchLibraryTool(),
		h.getSourceTool(),
		h.listSnipsTool(),
		h.getTranscriptSegmentsTool(),
		h.listNotesTool(),
		h.listQuestionsTool(),
		h.getQuestionBundleTool(),
		h.getThemeBundleTool(),
	}
}

type libraryToolHandlers struct {
	store   *store.Store
	baseURL string
}

func (handlers libraryToolHandlers) sourceLink(sourceType, sourceID string, start float64) string {
	u := fmt.Sprintf("%s/sources/%s/%s", handlers.baseURL, sourceType, sourceID)
	if start > 0 {
		u += fmt.Sprintf("?t=%.1f", start)
	}
	return u
}

func (handlers libraryToolHandlers) searchLibraryTool() Tool {
	return Tool{
		Name:        "search_library",
		Description: "在用户的播客与文档资料库里做全文检索，返回命中的原文片段、所属来源与可跳转的链接。",
		Schema: map[string]any{"type": "object", "required": []string{"query"}, "properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "检索词或问题"},
			"limit": map[string]any{"type": "integer", "description": "最多返回条数，默认 8，上限 20"},
		}},
		Run: handlers.searchLibrary,
	}
}

func (handlers libraryToolHandlers) getSourceTool() Tool {
	return Tool{
		Name:        "get_source",
		Description: "读取一个来源（单集、上传或文档）的知识卡片：摘要、关键要点、金句与标签。",
		Schema: map[string]any{"type": "object", "required": []string{"source_type", "source_id"}, "properties": map[string]any{
			"source_type": map[string]any{"type": "string", "enum": []string{"episode", "upload", "document"}},
			"source_id":   map[string]any{"type": "string"},
		}},
		Run: handlers.getSource,
	}
}

func (handlers libraryToolHandlers) listSnipsTool() Tool {
	return Tool{
		Name:        "list_snips",
		Description: "列出用户在收听时保存的片段（Snip），带转录原文、时间范围与来源。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"limit": map[string]any{"type": "integer", "description": "最多返回条数，默认 10，上限 50"},
		}},
		Run: handlers.listSnips,
	}
}

func (handlers libraryToolHandlers) getTranscriptSegmentsTool() Tool {
	return Tool{
		Name:        "get_transcript_segments",
		Description: "读取指定音频来源在可选时间窗口内的逐字转录片段（带时间戳与说话人）。",
		Schema: map[string]any{"type": "object", "required": []string{"source_type", "source_id"}, "properties": map[string]any{
			"source_type":   map[string]any{"type": "string", "enum": []string{"episode", "upload"}},
			"source_id":     map[string]any{"type": "string"},
			"start_seconds": map[string]any{"type": "number", "description": "可选：起始秒数"},
			"end_seconds":   map[string]any{"type": "number", "description": "可选：结束秒数"},
			"limit":         map[string]any{"type": "integer", "description": "最多返回段数，默认 30，上限 100"},
		}},
		Run: handlers.getTranscriptSegments,
	}
}

func (handlers libraryToolHandlers) listNotesTool() Tool {
	return Tool{
		Name:        "list_notes",
		Description: "列出用户的个人笔记（区分忠实于原文的来源笔记与个人理解笔记）。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"source_type": map[string]any{"type": "string", "enum": []string{"episode", "upload", "document"}},
			"source_id":   map[string]any{"type": "string"},
			"limit":       map[string]any{"type": "integer", "description": "最多返回条数，默认 15，上限 50"},
		}},
		Run: handlers.listNotes,
	}
}

func (handlers libraryToolHandlers) listQuestionsTool() Tool {
	return Tool{
		Name:        "list_questions",
		Description: "列出用户正在探索的学习问题（LearningQuestion）及目标与状态。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"query":  map[string]any{"type": "string", "description": "可选关键词过滤"},
			"status": map[string]any{"type": "string", "description": "可选状态过滤：active、paused、resolved、archived"},
			"limit":  map[string]any{"type": "integer", "description": "最多返回条数，默认 15，上限 50"},
		}},
		Run: handlers.listQuestions,
	}
}

func (handlers libraryToolHandlers) searchLibrary(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Query) == "" {
		return "", errors.New("需要参数 query")
	}
	a.Limit = clamp(a.Limit, 8, 20)
	res, err := handlers.store.Retrieve(ctx, store.KnowledgeRetrieveQuery{Search: store.KnowledgeSearchQuery{Text: a.Query, PerPage: a.Limit}})
	if err != nil {
		return "", fmt.Errorf("检索失败：%w", err)
	}
	if len(res.Hits) == 0 {
		return "没有找到相关内容。", nil
	}
	var b strings.Builder
	for i, h := range res.Hits {
		fmt.Fprintf(&b, "%d. 《%s》（%s）%s\n   %s\n   %s\n", i+1, h.Title, h.Kind, timeLabel(h.Position, h.SegmentID != ""), h.Snippet, handlers.sourceLink(h.SourceType, h.SourceID, startOf(h)))
	}
	return b.String(), nil
}

func (handlers libraryToolHandlers) getSource(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		SourceType string `json:"source_type"`
		SourceID   string `json:"source_id"`
		Version    int    `json:"version"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	sourceType, sourceID := strings.TrimSpace(a.SourceType), strings.TrimSpace(a.SourceID)
	if !validSourceType(sourceType) {
		return "", errors.New("source_type 必须是 episode、upload 或 document")
	}
	if sourceID == "" {
		return "", errors.New("需要参数 source_id")
	}
	if a.Version < 0 {
		return "", errors.New("version 必须是正整数（省略读取当前版本）")
	}
	current, err := handlers.store.GetCurrentVersion(ctx, models.SourceType(sourceType), sourceID, store.KindKnowledgeCard)
	if err != nil {
		return "", errors.New("该来源还没有知识卡片")
	}
	version := current
	if a.Version > 0 {
		version, err = handlers.store.GetArtifactVersion(ctx, models.SourceType(sourceType), sourceID, store.KindKnowledgeCard, a.Version)
		if err != nil {
			return "", fmt.Errorf("该来源没有知识卡片版本 v%d", a.Version)
		}
	}
	var card provider.KnowledgeCard
	if err := json.Unmarshal([]byte(version.Payload), &card); err != nil {
		return "", errors.New("知识卡片数据损坏")
	}
	return renderCard(&card, handlers.sourceLink(sourceType, sourceID, 0), version.Version, current.Version), nil
}

type snipSnapshot struct {
	version  int
	segments map[string]string
	invalid  string
}

func (handlers libraryToolHandlers) loadSnipSnapshot(ctx context.Context, snapshotID string) snipSnapshot {
	snap, segs, _, err := handlers.store.SnapshotContent(ctx, snapshotID)
	if err != nil {
		return snipSnapshot{invalid: "快照已失效，无法读取原文（片段仍保留）"}
	}
	sc := snipSnapshot{version: snap.ContentVersion, segments: map[string]string{}}
	for _, sg := range segs {
		sc.segments[sg.ID] = sg.Text
	}
	return sc
}

func (handlers libraryToolHandlers) listSnips(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Limit int `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil { // 参数可省略，但格式错误必须报错
		return "", err
	}
	list, err := handlers.store.ListLearningExcerpts(ctx, clamp(a.Limit, 10, 50))
	if err != nil {
		return "", fmt.Errorf("读取片段失败：%w", err)
	}
	if len(list) == 0 {
		return "还没有保存的片段。", nil
	}
	texts := map[string]snipSnapshot{}
	var b strings.Builder
	for i, e := range list {
		sc, ok := texts[e.SnapshotID]
		if !ok {
			sc = handlers.loadSnipSnapshot(ctx, e.SnapshotID)
			texts[e.SnapshotID] = sc
		}
		var parts []string
		for _, id := range e.SegmentIDs {
			if t := strings.TrimSpace(sc.segments[id]); t != "" {
				parts = append(parts, t)
			}
		}
		fmt.Fprintf(&b, "%d. 《%s》%s\n", i+1, e.SourceTitle, timeLabel(e.StartSeconds, true))
		if sc.invalid != "" {
			fmt.Fprintf(&b, "   证据：%s\n", sc.invalid)
		} else {
			fmt.Fprintf(&b, "   原文（转录快照 v%d）：%s\n", sc.version, strings.Join(parts, " "))
		}
		if strings.TrimSpace(e.Note) != "" {
			fmt.Fprintf(&b, "   个人备注（非原文）：%s\n", strings.TrimSpace(e.Note))
		}
		fmt.Fprintf(&b, "   %s\n", handlers.sourceLink(string(e.SourceType), e.SourceID, e.StartSeconds))
	}
	return b.String(), nil
}

func validateTranscriptArgs(sourceType, sourceID string, start, end float64, version int) error {
	if sourceID == "" || (sourceType != "episode" && sourceType != "upload") {
		return errors.New("需要有效参数 source_type（episode/upload）与 source_id")
	}
	if start < 0 || end < 0 {
		return errors.New("时间范围不能为负数")
	}
	if start > 0 && end > 0 && end <= start {
		return errors.New("end_seconds 必须大于 start_seconds")
	}
	if version < 0 {
		return errors.New("version 必须是正整数（省略读取当前版本）")
	}
	return nil
}

func (handlers libraryToolHandlers) getTranscriptSegments(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		SourceType   string  `json:"source_type"`
		SourceID     string  `json:"source_id"`
		StartSeconds float64 `json:"start_seconds"`
		EndSeconds   float64 `json:"end_seconds"`
		Limit        int     `json:"limit"`
		Version      int     `json:"version"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	sourceType, sourceID := strings.TrimSpace(a.SourceType), strings.TrimSpace(a.SourceID)
	if err := validateTranscriptArgs(sourceType, sourceID, a.StartSeconds, a.EndSeconds, a.Version); err != nil {
		return "", err
	}
	current, err := handlers.store.GetCurrentVersion(ctx, models.SourceType(sourceType), sourceID, store.KindTranscript)
	if err != nil {
		return "", errors.New("该来源尚无转录稿")
	}
	version := current
	if a.Version > 0 {
		version, err = handlers.store.GetArtifactVersion(ctx, models.SourceType(sourceType), sourceID, store.KindTranscript, a.Version)
		if err != nil {
			return "", fmt.Errorf("该来源没有转录版本 v%d", a.Version)
		}
	}
	var tp provider.TranscriptPayload
	if err := json.Unmarshal([]byte(version.Payload), &tp); err != nil {
		return "", errors.New("转录数据损坏")
	}
	mappings, _ := handlers.store.ListSpeakerMappings(ctx, models.SourceType(sourceType), sourceID, version.Version)
	lim := clamp(a.Limit, 30, 100)
	var b strings.Builder
	fmt.Fprintf(&b, "转录版本 v%d（%s）\n", version.Version, currentOrHistory(version.Version, current.Version))
	if len(mappings) > 0 {
		b.WriteString("说话人实名仅来自该转录版本已确认的映射；未确认标签保持原样。\n")
	} else {
		b.WriteString("说话人标签未确认，未应用实名。\n")
	}
	b.WriteString("\n")
	count := 0
	for _, seg := range tp.Segments {
		if a.EndSeconds > 0 && seg.Start > a.EndSeconds {
			continue
		}
		if a.StartSeconds > 0 && seg.End < a.StartSeconds {
			continue
		}
		spk := ""
		if seg.Speaker != "" {
			name := seg.Speaker
			if confirmed := mappings[seg.Speaker]; confirmed != "" {
				name = confirmed
			}
			spk = "[" + name + "] "
		}
		fmt.Fprintf(&b, "[%s %s] %s%s\n", seg.ID, timeLabel(seg.Start, true), spk, seg.Text)
		count++
		if count >= lim {
			break
		}
	}
	if count == 0 {
		return "指定时间范围内没有匹配的转录片段。", nil
	}
	return b.String(), nil
}

func (handlers libraryToolHandlers) listSourceNotes(ctx context.Context, sourceType, sourceID string, lim int) (string, error) {
	notes, err := handlers.store.ListOwnerNotes(ctx, models.SourceType(sourceType), sourceID)
	if err != nil {
		return "", err
	}
	if len(notes) == 0 {
		return "该来源下还没有笔记。", nil
	}
	var b strings.Builder
	for i, n := range notes {
		if i >= lim {
			break
		}
		label := "我的理解（个人文本，非原文）"
		if n.Kind == "source_note" {
			label = "来源笔记（带引用，可核验）"
		}
		fmt.Fprintf(&b, "%d. [%s] %s\n   %s\n", i+1, label, n.Content, handlers.sourceLink(string(n.SourceType), n.SourceID, 0))
	}
	return b.String(), nil
}

func (handlers libraryToolHandlers) listNotes(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		SourceType string `json:"source_type"`
		SourceID   string `json:"source_id"`
		Limit      int    `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	a.SourceType, a.SourceID = strings.TrimSpace(a.SourceType), strings.TrimSpace(a.SourceID)
	if (a.SourceType == "") != (a.SourceID == "") {
		return "", errors.New("按来源列出笔记时，source_type 与 source_id 必须同时提供")
	}
	if a.SourceType != "" && !validSourceType(a.SourceType) {
		return "", errors.New("source_type 必须是 episode、upload 或 document")
	}
	lim := clamp(a.Limit, 15, 50)
	if a.SourceType != "" && a.SourceID != "" {
		return handlers.listSourceNotes(ctx, a.SourceType, a.SourceID, lim)
	}
	res, err := handlers.store.SearchKnowledge(ctx, store.KnowledgeSearchQuery{Kind: "notes", PerPage: lim})
	if err != nil {
		return "", err
	}
	if len(res.Hits) == 0 {
		return "还没有保存的个人笔记。", nil
	}
	var b strings.Builder
	for i, h := range res.Hits {
		fmt.Fprintf(&b, "%d. 《%s》（%s）\n   %s\n   %s\n", i+1, h.Title, h.Kind, h.Snippet, handlers.sourceLink(h.SourceType, h.SourceID, startOf(h)))
	}
	return b.String(), nil
}

func (handlers libraryToolHandlers) listQuestions(ctx context.Context, raw json.RawMessage) (string, error) {
	var a struct {
		Query  string `json:"query"`
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	query, status := strings.TrimSpace(a.Query), strings.TrimSpace(a.Status)
	if len([]rune(query)) > 200 {
		return "", errors.New("query 最长 200 个字符")
	}
	if status != "" && !validQuestionStatus(status) {
		return "", errors.New("status 必须是 active、paused、resolved 或 archived")
	}
	lim := clamp(a.Limit, 15, 50)
	qs, err := handlers.store.ListLearningQuestions(ctx, query, status)
	if err != nil {
		return "", err
	}
	if len(qs) == 0 {
		return "还没有记录的学习问题。", nil
	}
	var b strings.Builder
	for i, q := range qs {
		if i >= lim {
			break
		}
		fmt.Fprintf(&b, "%d. [%s] %s\n   目标：%s\n", i+1, q.Status, q.Body, q.Goal)
	}
	return b.String(), nil
}

func (handlers libraryToolHandlers) getQuestionBundleTool() Tool {
	return Tool{
		Name:        "get_question_bundle",
		Description: "读取学习问题及其关联来源、证据和个人笔记。",
		Schema: map[string]any{"type": "object", "required": []string{"question_id"}, "properties": map[string]any{
			"question_id": map[string]any{"type": "string"},
		}},
		Run: handlers.getQuestionBundle,
	}
}

func (handlers libraryToolHandlers) getThemeBundleTool() Tool {
	return Tool{
		Name:        "get_theme_bundle",
		Description: "列出主题，或读取一个主题下关联的要点及其原始引用。",
		Schema: map[string]any{"type": "object", "properties": map[string]any{
			"theme_id": map[string]any{"type": "string"},
		}},
		Run: handlers.getThemeBundle,
	}
}

type bundleKeyPoint struct {
	ID          string            `json:"id"`
	Content     string            `json:"content"`
	Description string            `json:"description"`
	Citations   json.RawMessage   `json:"citations"`
	SourceType  models.SourceType `json:"source_type"`
	SourceID    string            `json:"source_id"`
	SourceTitle string            `json:"source_title"`
	SourceURL   string            `json:"source_url"`
	CardVersion int               `json:"card_version"`
	Start       float64           `json:"start_seconds"`
	End         float64           `json:"end_seconds"`
}

func (handlers libraryToolHandlers) bundleSourceLink(sourceType, sourceID string, position float64) string {
	id := url.PathEscape(sourceID)
	if sourceType == string(models.SourceDocument) {
		return fmt.Sprintf("%s/documents/%s#%s-p%04d", handlers.baseURL, id, id, int(position))
	}
	return handlers.sourceLink(sourceType, id, position)
}

func (handlers libraryToolHandlers) keyPointBundleEntry(ctx context.Context, id string) (*bundleKeyPoint, error) {
	point, err := handlers.store.GetKeyPoint(ctx, id)
	if err != nil {
		return nil, err
	}
	return &bundleKeyPoint{
		ID: point.ID, Content: point.Content, Description: point.Description,
		Citations: json.RawMessage(point.CitationsJSON), CardVersion: point.CardVersion,
		SourceType: point.SourceType, SourceID: point.SourceID, SourceTitle: point.SourceTitle,
		SourceURL: handlers.bundleSourceLink(string(point.SourceType), point.SourceID, point.TimeStart),
		Start:     point.TimeStart, End: point.TimeEnd,
	}, nil
}

type questionBundleEntry struct {
	Relation    store.LearningQuestionRelation `json:"relation"`
	SourceURL   string                         `json:"source_url,omitempty"`
	Title       string                         `json:"title,omitempty"`
	KeyPoint    *bundleKeyPoint                `json:"keypoint,omitempty"`
	Note        *models.OwnerNote              `json:"note,omitempty"`
	Evidence    *models.SourceSnapshot         `json:"evidence,omitempty"`
	EvidenceURL string                         `json:"evidence_url,omitempty"`
	Missing     bool                           `json:"missing,omitempty"`
}

type questionBundle struct {
	Question       *store.LearningQuestion          `json:"question"`
	SourceClaims   []questionBundleEntry            `json:"source_claims"`
	OwnerNotes     []questionBundleEntry            `json:"owner_notes"`
	Sources        []questionBundleEntry            `json:"sources"`
	OtherRelations []store.LearningQuestionRelation `json:"other_relations,omitempty"`
}

func (handlers libraryToolHandlers) getQuestionBundle(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID string `json:"question_id"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return "", errors.New("需要参数 question_id")
	}
	question, err := handlers.store.GetLearningQuestion(ctx, id)
	if err != nil {
		return "", err
	}
	relations, err := handlers.store.ListLearningQuestionRelations(ctx, id)
	if err != nil {
		return "", err
	}
	bundle := questionBundle{Question: question, SourceClaims: []questionBundleEntry{}, OwnerNotes: []questionBundleEntry{}, Sources: []questionBundleEntry{}}
	for _, relation := range relations {
		if err := handlers.addQuestionBundleRelation(ctx, &bundle, relation); err != nil {
			return "", fmt.Errorf("读取关联 %s %s：%w", relation.Kind, relation.ObjectID, err)
		}
	}
	return bundleJSON(bundle)
}

func (handlers libraryToolHandlers) addQuestionBundleRelation(ctx context.Context, bundle *questionBundle, relation store.LearningQuestionRelation) error {
	entry := questionBundleEntry{Relation: relation}
	if relation.SourceID != "" {
		entry.SourceURL = handlers.bundleSourceLink(relation.SourceType, relation.SourceID, 0)
	}
	var target *[]questionBundleEntry
	var err error
	switch relation.Kind {
	case "source":
		entry.Title = handlers.store.SourceTitle(ctx, models.SourceType(relation.SourceType), relation.SourceID)
		target = &bundle.Sources
	case "note":
		entry.Note, err = handlers.store.GetOwnerNote(ctx, relation.ObjectID)
		target = &bundle.OwnerNotes
	case "keypoint":
		entry.KeyPoint, err = handlers.keyPointBundleEntry(ctx, relation.ObjectID)
		if entry.KeyPoint != nil {
			entry.SourceURL = entry.KeyPoint.SourceURL
		}
		target = &bundle.SourceClaims
	case "evidence":
		entry.Evidence, err = handlers.store.GetSourceSnapshot(ctx, relation.ObjectID)
		if entry.Evidence != nil {
			entry.EvidenceURL = handlers.baseURL + "/evidence/" + entry.Evidence.ID
			entry.Missing = entry.Evidence.Status == models.SnapshotPurged
		}
		target = &bundle.SourceClaims
	default:
		bundle.OtherRelations = append(bundle.OtherRelations, relation)
		return nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	entry.Missing = entry.Missing || err != nil
	*target = append(*target, entry)
	return nil
}

type themeBundleKeyPoint struct {
	bundleKeyPoint
	Relationship string `json:"relationship"`
}

func (handlers libraryToolHandlers) getThemeBundle(ctx context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		ID string `json:"theme_id"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return handlers.listThemeBundles(ctx)
	}
	theme, err := handlers.store.GetTheme(ctx, id)
	if err != nil {
		return "", err
	}
	relations, err := handlers.store.ListThemeKeyPoints(ctx, id)
	if err != nil {
		return "", err
	}
	points := make([]themeBundleKeyPoint, 0, len(relations))
	for _, relation := range relations {
		point, err := handlers.keyPointBundleEntry(ctx, relation.KeyPointID)
		if err != nil {
			return "", err
		}
		points = append(points, themeBundleKeyPoint{bundleKeyPoint: *point, Relationship: relation.Relationship})
	}
	return bundleJSON(struct {
		Theme     *models.Theme         `json:"theme"`
		KeyPoints []themeBundleKeyPoint `json:"keypoints"`
	}{Theme: theme, KeyPoints: points})
}

func (handlers libraryToolHandlers) listThemeBundles(ctx context.Context) (string, error) {
	profiles, err := handlers.store.ListEditorialProfiles(ctx)
	if err != nil {
		return "", err
	}
	themes := []*models.Theme{}
	for _, profile := range profiles {
		items, err := handlers.store.ListThemes(ctx, profile.ID)
		if err != nil {
			return "", err
		}
		themes = append(themes, items...)
	}
	return bundleJSON(struct {
		Themes []*models.Theme `json:"themes"`
	}{Themes: themes})
}

func bundleJSON(value any) (string, error) {
	data, err := json.Marshal(value)
	return string(data), err
}

func clamp(n, def, max int) int {
	if n <= 0 {
		return def
	}
	return min(n, max)
}

func startOf(h store.KnowledgeSearchHit) float64 {
	if h.SegmentID != "" {
		return h.Position
	}
	return 0
}

func timeLabel(sec float64, show bool) string {
	if !show {
		return ""
	}
	s := int(sec)
	return fmt.Sprintf("@ %d:%02d", s/60, s%60)
}

// renderCard 渲染卡片文本：版本身份在前，原文与 AI 文字分开标注。
// version/currentVersion 用于说明读到的是当前版本还是历史版本。
func renderCard(c *provider.KnowledgeCard, url string, version, currentVersion int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n来源页：%s\n", c.Title, url)
	if version > 0 {
		fmt.Fprintf(&b, "知识卡片版本 v%d（%s）\n", version, currentOrHistory(version, currentVersion))
	}
	b.WriteString("\n")
	if c.Summary.Text != "" {
		fmt.Fprintf(&b, "## 摘要（AI 归纳·非原文）\n%s\n\n", c.Summary.Text)
	}
	if len(c.KeyPoints) > 0 {
		b.WriteString("## 关键要点（AI 归纳·非原文）\n")
		for _, k := range c.KeyPoints {
			line := "- " + k.Content
			if k.Description != "" {
				line += "：" + k.Description
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}
	if len(c.Quotes) > 0 {
		b.WriteString("## 金句（逐字原文）\n")
		for _, q := range c.Quotes {
			b.WriteString("> " + q.Text + "\n")
		}
		b.WriteString("\n")
	}
	if len(c.Mentions) > 0 {
		b.WriteString("## 提及物与概念（AI 摘录，非原文）\n")
		for _, m := range c.Mentions {
			line := "- " + m.Name
			if m.Note != "" {
				line += "（" + m.Note + "）"
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n")
	}
	if len(c.Tags) > 0 {
		b.WriteString("标签（AI 分类）：" + strings.Join(c.Tags, "、") + "\n")
	}
	return b.String()
}

// decodeArgs 解析工具参数。格式错误必须显式报错，不能静默当作空参数。
func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return errors.New("参数格式错误：需要 JSON 对象")
	}
	return nil
}

func validSourceType(t string) bool {
	return t == "episode" || t == "upload" || t == "document"
}

var learningQuestionStatuses = []string{"active", "paused", "resolved", "archived"}

func validQuestionStatus(status string) bool {
	for _, s := range learningQuestionStatuses {
		if status == s {
			return true
		}
	}
	return false
}

// currentOrHistory 说明读到的版本相对当前版本的身份。
func currentOrHistory(version, currentVersion int) string {
	if version >= currentVersion {
		return "当前版本"
	}
	return fmt.Sprintf("历史版本；当前 v%d", currentVersion)
}
