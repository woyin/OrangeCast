package provider

import (
	"testing"
)

func testSegments() []Segment {
	return []Segment{
		{ID: "seg-0001", Start: 0, End: 5, Text: "主权财富基金正在改变全球投资格局"},
		{ID: "seg-0002", Start: 5, End: 10, Text: "新加坡政府投资公司是典型的长期投资者"},
		{ID: "seg-0003", Start: 10, End: 15, Text: "The future of AI depends on data governance."},
	}
}

func TestValidateCard_ValidCitations(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "主权财富基金",
		Summary:   CitedText{Text: "概述", Citations: []string{"seg-0001", "seg-0002"}},
		KeyPoints: []KeyPoint{{Content: "要点", Description: "d", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "章", Gist: "g", Citations: []string{"seg-0002"}}},
		Quotes:    []Quote{{Text: "主权财富基金正在改变全球投资格局", Citations: []string{"seg-0001"}}},
	}
	got, err := ValidateCard(card, testSegments())
	if err != nil {
		t.Fatalf("有效卡片不应报错: %v", err)
	}
	if got.Title != "主权财富基金" || len(got.Quotes) != 1 {
		t.Errorf("清洗结果不符: %+v", got)
	}
}

func TestValidateCard_RejectsUnknownCitation(t *testing.T) {
	card := &KnowledgeCard{
		Title:   "T",
		Summary: CitedText{Text: "S", Citations: []string{"seg-9999"}}, // 不存在
	}
	_, err := ValidateCard(card, testSegments())
	if err == nil {
		t.Fatal("引用不存在的 Segment 应被拒绝")
	}
	if _, ok := err.(*ErrNoValidCitations); !ok {
		t.Errorf("应返回 ErrNoValidCitations，实际 %T", err)
	}
}

func TestValidateCard_DropsNonVerbatimQuote(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Description: "d", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Gist: "g", Citations: []string{"seg-0001"}}},
		Quotes: []Quote{
			{Text: "改变全球投资格局", Citations: []string{"seg-0001"}},             // 子串，逐字
			{Text: "投资格局正在改变全球", Citations: []string{"seg-0001"}},           // 乱序，应省略
			{Text: "主权财富基金正在改变全球投资格局而且很长", Citations: []string{"seg-0001"}}, // 超范围，应省略
		},
	}
	got, err := ValidateCard(card, testSegments())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Quotes) != 1 || got.Quotes[0].Text != "改变全球投资格局" {
		t.Errorf("应只保留逐字子串金句，实际 %+v", got.Quotes)
	}
}

func TestValidateCard_EnglishVerbatim(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "AI",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0003"}},
		KeyPoints: []KeyPoint{{Content: "KP", Description: "d", Citations: []string{"seg-0003"}}},
		Chapters:  []Chapter{{Title: "CH", Gist: "g", Citations: []string{"seg-0003"}}},
		Quotes:    []Quote{{Text: "The future of AI depends on data governance.", Citations: []string{"seg-0003"}}},
	}
	got, err := ValidateCard(card, testSegments())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Quotes) != 1 {
		t.Error("英文逐字金句应保留")
	}
}

// TestValidateCard_SkipsEmptyOrInvalidQuotes 验证空金句与无效引用的金句被省略。
// 覆盖 ValidateCard 中金句为空或 Citation 无效 → continue 分支。
func TestValidateCard_SkipsEmptyOrInvalidQuotes(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Description: "d", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Gist: "g", Citations: []string{"seg-0001"}}},
		Quotes: []Quote{
			{Text: "   ", Citations: []string{"seg-0001"}}, // 空白金句 → 省略
			{Text: "x", Citations: []string{"seg-9999"}},   // 无效引用 → 省略
		},
	}
	got, err := ValidateCard(card, testSegments())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Quotes) != 0 {
		t.Fatalf("空/无效金句应省略，实际 %d", len(got.Quotes))
	}
}

func TestResolveCitationRange(t *testing.T) {
	start, end, ok := ResolveCitationRange("seg-0002", testSegments())
	if !ok || start != 5 || end != 10 {
		t.Errorf("解析时间范围错误: %v %v %v", start, end, ok)
	}
	if _, _, ok := ResolveCitationRange("nope", testSegments()); ok {
		t.Error("未知 citation 不应解析成功")
	}
}

// TestResolveCitationSpan 验证多 Citation 聚合时间范围：min(start)–max(end)。
func TestResolveCitationSpan(t *testing.T) {
	segs := testSegments()
	// 跨 seg-0001(0-5) 与 seg-0003(10-15) → 0-15
	start, end, ok := ResolveCitationSpan([]string{"seg-0001", "seg-0003"}, segs)
	if !ok || start != 0 || end != 15 {
		t.Errorf("跨段聚合错误: %v %v %v", start, end, ok)
	}
	// 空引用 → ok=false
	if _, _, ok := ResolveCitationSpan(nil, segs); ok {
		t.Error("空引用应 ok=false")
	}
	// 含未知引用 → 忽略未知，已知仍解析
	start, end, ok = ResolveCitationSpan([]string{"seg-9999", "seg-0002"}, segs)
	if !ok || start != 5 || end != 10 {
		t.Errorf("应忽略未知引用并解析已知: %v %v %v", start, end, ok)
	}
	// 全部未知 → ok=false
	if _, _, ok := ResolveCitationSpan([]string{"seg-x", "seg-y"}, segs); ok {
		t.Error("全部未知引用应 ok=false")
	}
}

// TestResolveReferenceRange 验证 Reference 聚合时间范围（程序计算，不声称逐字）。
func TestResolveReferenceRange(t *testing.T) {
	segs := testSegments()
	start, end := ResolveReferenceRange([]string{"seg-0001", "seg-0003"}, segs)
	if start != 0 || end != 15 {
		t.Errorf("Reference 聚合错误: %v %v", start, end)
	}
	// 空引用 → 0,0
	start, end = ResolveReferenceRange(nil, segs)
	if start != 0 || end != 0 {
		t.Errorf("空引用应 0,0，实际 %v %v", start, end)
	}
	// 未知引用 → 0,0
	start, end = ResolveReferenceRange([]string{"seg-x"}, segs)
	if start != 0 || end != 0 {
		t.Errorf("未知引用应 0,0，实际 %v %v", start, end)
	}
}

// TestTruncate 验证 truncate 截断逻辑：短于等于 n 原样返回，超长截断加省略号。
func TestTruncate(t *testing.T) {
	if got := truncate("abc", 5); got != "abc" {
		t.Errorf("短文本应原样，实际 %q", got)
	}
	if got := truncate("abcdef", 3); got != "abc..." {
		t.Errorf("超长应截断加省略号，实际 %q", got)
	}
	if got := truncate("", 3); got != "" {
		t.Errorf("空串应原样，实际 %q", got)
	}
}

// TestErrNoValidCitations_Error 验证 ErrNoValidCitations 的错误消息格式。
func TestErrNoValidCitations_Error(t *testing.T) {
	e := &ErrNoValidCitations{Detail: "无有效引用"}
	want := "证据校验失败：无有效引用"
	if got := e.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

// TestValidateCard_NilCard 验证传入 nil 卡片返回 ErrNoValidCitations。
func TestValidateCard_NilCard(t *testing.T) {
	_, err := ValidateCard(nil, testSegments())
	if err == nil {
		t.Fatal("nil 卡片应报错")
	}
	if _, ok := err.(*ErrNoValidCitations); !ok {
		t.Errorf("应返回 ErrNoValidCitations，实际 %T", err)
	}
}

// TestValidateCard_ChaptersMissing 验证缺少有效 Citation 的 chapters 导致直接拒绝。
func TestValidateCard_ChaptersMissing(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "", Citations: []string{"seg-9999"}}}, // 无效
	}
	_, err := ValidateCard(card, testSegments())
	if err == nil {
		t.Fatal("chapters 全部缺少有效 Citation 应报错")
	}
	if _, ok := err.(*ErrNoValidCitations); !ok {
		t.Errorf("应返回 ErrNoValidCitations，实际 %T", err)
	}
}

// TestQuoteVerbatim_EdgeCases 验证金句逐字校验的边界分支。
// 覆盖 quoteVerbatim 中空引号返回 false 与未知引用跳过分支。
func TestQuoteVerbatim_EdgeCases(t *testing.T) {
	segs := testSegments()
	idx := segmentIndex(segs)
	// 空引号（含纯空白）→ false
	if quoteVerbatim("   ", []string{"seg-0001"}, idx) {
		t.Error("纯空白引号应返回 false")
	}
	// 引用不存在的 Segment → continue 后无匹配 → false
	if quoteVerbatim("主权财富基金正在改变全球投资格局", []string{"seg-9999"}, idx) {
		t.Error("引用不存在的 Segment 应返回 false")
	}
	// 空引文 + 已知引用 → false（q 为空）
	if quoteVerbatim("", []string{"seg-0001"}, idx) {
		t.Error("空引文应返回 false")
	}
}

// TestNormalize 验证规范化空白逻辑（去首尾、压缩连续空白）。
func TestNormalize(t *testing.T) {
	if got := normalize("  hello   world  "); got != "hello world" {
		t.Errorf("应压缩空白，实际 %q", got)
	}
	if got := normalize(""); got != "" {
		t.Errorf("空串应规范化为空，实际 %q", got)
	}
	// 含制表符/换行 → 统一为单空格
	if got := normalize("a\tb\nc"); got != "a b c" {
		t.Errorf("应把制表符/换行压为空格，实际 %q", got)
	}
}

// TestSegmentIndex 验证 segmentIndex 建立 Segment.ID → Segment 查找表。
func TestSegmentIndex(t *testing.T) {
	idx := segmentIndex(testSegments())
	if _, ok := idx["seg-0001"]; !ok {
		t.Error("seg-0001 应在索引中")
	}
	if _, ok := idx["seg-9999"]; ok {
		t.Error("seg-9999 不应在索引中")
	}
	if len(idx) != 3 {
		t.Errorf("索引应含 3 个 Segment，实际 %d", len(idx))
	}
}

// TestValidCitations 验证去重保序与未知 ID 过滤。
func TestValidCitations(t *testing.T) {
	segs := segmentIndex(testSegments())
	// 含重复与未知 → 去重保序过滤
	got := validCitations([]string{"seg-0002", "seg-9999", "seg-0002", "seg-0001"}, segs)
	want := []string{"seg-0002", "seg-0001"}
	if len(got) != len(want) {
		t.Fatalf("应保留 2 个，实际 %d: %v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个应为 %q，实际 %q", i, want[i], got[i])
		}
	}
	// 空输入 → 空
	if got := validCitations(nil, segs); len(got) != 0 {
		t.Errorf("空输入应返回空，实际 %v", got)
	}
	// 含前后空白的 ID 应被 TrimSpace 后匹配
	if got := validCitations([]string{"  seg-0001  "}, segs); len(got) != 1 || got[0] != "seg-0001" {
		t.Errorf("应 TrimSpace 后匹配，实际 %v", got)
	}
}

// TestValidateCard_KeyPointsMissing 验证 keypoints 全部缺少有效 Citation 时直接拒绝。
// 覆盖 ValidateCard 中 "keyPoints 全部缺少有效 Citation" 分支。
func TestValidateCard_KeyPointsMissing(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-9999"}}}, // 全部无效
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
	}
	_, err := ValidateCard(card, testSegments())
	if err == nil {
		t.Fatal("keypoints 全部缺少有效 Citation 应报错")
	}
	if _, ok := err.(*ErrNoValidCitations); !ok {
		t.Errorf("应返回 ErrNoValidCitations，实际 %T", err)
	}
}

// TestValidateCard_EmptyTitle 验证所有内容有效但 title 为空时拒绝。
// 覆盖 ValidateCard 中 "title 为空" 分支。
func TestValidateCard_EmptyTitle(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "   ", // 规范化后为空
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
	}
	_, err := ValidateCard(card, testSegments())
	if err == nil {
		t.Fatal("title 为空应报错")
	}
	if _, ok := err.(*ErrNoValidCitations); !ok {
		t.Errorf("应返回 ErrNoValidCitations，实际 %T", err)
	}
}

// TestValidateCard_SummaryMissing 验证 summary 缺失或无有效 Citation 时拒绝。
// 覆盖 ValidateCard 中 "summary 必须包含有效 Citation" 分支。
func TestValidateCard_SummaryMissing(t *testing.T) {
	// summary 文本为空
	card1 := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
	}
	if _, err := ValidateCard(card1, testSegments()); err == nil {
		t.Fatal("summary 文本为空应报错")
	}
	// summary 无有效 Citation
	card2 := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-9999"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
	}
	if _, err := ValidateCard(card2, testSegments()); err == nil {
		t.Fatal("summary 无有效 Citation 应报错")
	}
}

// TestCoalesceMicroSegments_PreservesOriginalIdentity 验证碎片合并是派生视图：
// 原分段 ID 不被改写，派生分段用 SourceIDs 指回被合并的原始分段。
func TestCoalesceMicroSegments_PreservesOriginalIdentity(t *testing.T) {
	raw := []Segment{
		{ID: "seg-0001", Start: 0, End: 1.2, Text: "今天我们聊聊", Speaker: "S1"},
		{ID: "seg-0002", Start: 1.3, End: 2.5, Text: "分布式系统的", Speaker: "S1"},
		{ID: "seg-0003", Start: 2.6, End: 4.0, Text: "一致性保障。", Speaker: "S1"},
		{ID: "seg-0004", Start: 4.2, End: 5.5, Text: "Hello", Speaker: "S2"},
	}
	merged := MergedSegments(raw)
	if len(merged) != 2 {
		t.Fatalf("应合并为 2 句，实际 %+v", merged)
	}
	if merged[0].ID != "seg-0001" || len(merged[0].SourceIDs) != 3 {
		t.Fatalf("派生分段应带原始来源: %+v", merged[0])
	}
	if merged[0].SourceIDs[0] != "seg-0001" || merged[0].SourceIDs[2] != "seg-0003" {
		t.Errorf("SourceIDs 应按原顺序保留: %v", merged[0].SourceIDs)
	}
	if merged[1].ID != "seg-0002" || len(merged[1].SourceIDs) != 1 || merged[1].SourceIDs[0] != "seg-0004" {
		t.Fatalf("未合并分段应保留自身来源: %+v", merged[1])
	}
	// 派生视图不得被分析流程用来替换原始分段：逐字金句校验必须落在原文分段上。
	if _, err := ValidateCard(&KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
		Quotes:    []Quote{{Text: "分布式系统的一致性保障。", Citations: []string{"seg-0003"}}},
	}, raw); err != nil {
		t.Fatalf("引用必须能落到原始分段: %v", err)
	}
	// 原切片必须完全不变：证据身份与既有历史引用仍可读。
	for i, want := range []string{"seg-0001", "seg-0002", "seg-0003", "seg-0004"} {
		if raw[i].ID != want || len(raw[i].SourceIDs) != 0 {
			t.Fatalf("原始分段被改写: %+v", raw[i])
		}
	}
}

// TestMentionsOnlyRealNames 验证提及物只保留通过真实候选引用验证的条目，
// 且证据（citations）与 AI 解释（note）分别标记。
func TestMentionsOnlyRealNames(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
		Mentions: []Mention{
			{Name: "《思考，快与慢》", Kind: "book", Note: "AI 补充：行为经济学经典", Citations: []string{"seg-0001"}},
			{Name: "丹尼尔·卡尼曼", Kind: "person", Citations: []string{"seg-0002"}},
			{Name: "模型编造的书", Kind: "book", Citations: []string{"seg-9999"}},
			{Name: "无引用概念", Kind: "concept"},
		},
	}
	cleaned, err := ValidateCard(card, testSegments())
	if err != nil {
		t.Fatalf("ValidateCard: %v", err)
	}
	if len(cleaned.Mentions) != 2 {
		t.Fatalf("只保留通过引用验证的提及物，实际 %+v", cleaned.Mentions)
	}
	if len(cleaned.Mentions[0].Citations) == 0 || cleaned.Mentions[0].Note == "" {
		t.Fatalf("证据与解释应分别保留: %+v", cleaned.Mentions[0])
	}
}

// TestValidateCard_MentionsAndCoalesceMicroSegments 验证提及物清洗与 Whisper 短句合并。
func TestValidateCard_MentionsAndCoalesceMicroSegments(t *testing.T) {
	card := &KnowledgeCard{
		Title:     "T",
		Summary:   CitedText{Text: "S", Citations: []string{"seg-0001"}},
		KeyPoints: []KeyPoint{{Content: "KP", Citations: []string{"seg-0001"}}},
		Chapters:  []Chapter{{Title: "CH", Citations: []string{"seg-0001"}}},
		Mentions: []Mention{
			{Name: "《思考，快与慢》", Kind: "BOOK", Note: "行为经济学著作", Citations: []string{"seg-0001"}},
			{Name: "《思考，快与慢》", Kind: "book", Citations: []string{"seg-0002"}}, // 重复忽略
			{Name: "未知分类概念", Kind: "other", Citations: []string{"seg-0002"}},
			{Name: "", Citations: []string{"seg-0001"}},
			{Name: "无效引用", Citations: []string{"seg-9999"}},
		},
	}
	cleaned, err := ValidateCard(card, testSegments())
	if err != nil {
		t.Fatalf("ValidateCard: %v", err)
	}
	if len(cleaned.Mentions) != 2 || cleaned.Mentions[0].Kind != "book" || cleaned.Mentions[1].Kind != "concept" {
		t.Fatalf("mentions 清洗异常: %+v", cleaned.Mentions)
	}

	raw := []Segment{
		{ID: "seg-0001", Start: 0, End: 1.2, Text: "今天我们聊聊", Speaker: "S1"},
		{ID: "seg-0002", Start: 1.3, End: 2.5, Text: "分布式系统的", Speaker: "S1"},
		{ID: "seg-0003", Start: 2.6, End: 4.0, Text: "一致性保障。", Speaker: "S1"},
		{ID: "seg-0004", Start: 4.2, End: 5.5, Text: "Hello", Speaker: "S2"},
		{ID: "seg-0005", Start: 5.6, End: 7.0, Text: "world!", Speaker: "S2"},
	}
	merged := CoalesceMicroSegments(raw)
	if len(merged) != 2 {
		t.Fatalf("应合并为 2 句，实际 %d: %+v", len(merged), merged)
	}
	if merged[0].ID != "seg-0001" || merged[0].Text != "今天我们聊聊分布式系统的一致性保障。" || merged[0].End != 4.0 {
		t.Errorf("中文短句合并异常: %+v", merged[0])
	}
	if merged[1].ID != "seg-0002" || merged[1].Text != "Hello world!" || merged[1].Speaker != "S2" {
		t.Errorf("英文短句合并异常: %+v", merged[1])
	}
}
