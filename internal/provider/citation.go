package provider

import (
	"fmt"
	"strings"
)

// TranscriptPayload 转录版本的持久化载荷（存入 artifact_versions.payload）。
// Segments 是证据层：既有 Citation、逐字金句与历史版本都指向这些 ID，写入后不得改写。
// MergedSegments 是可选的派生视图（碎片句合并），只用于阅读与后续降本，
// 与 Segments 并存保存，因此重跑或恢复历史版本时两者都仍可读。
type TranscriptPayload struct {
	Language       string    `json:"language"`
	Text           string    `json:"text"`
	Segments       []Segment `json:"segments"`
	MergedSegments []Segment `json:"merged_segments,omitempty"`
}

// ErrNoValidCitations 表示卡片内容无法满足证据契约（ADR-0008）：
// 核心项缺失或全部 Citation 无效，必须拒绝保存并重试，不能降级为无证据内容。
type ErrNoValidCitations struct{ Detail string }

func (e *ErrNoValidCitations) Error() string {
	return fmt.Sprintf("证据校验失败：%s", e.Detail)
}

// segmentIndex 建立 Segment.ID → Segment 的查找表。
func segmentIndex(segments []Segment) map[string]Segment {
	m := make(map[string]Segment, len(segments))
	for _, s := range segments {
		m[s.ID] = s
	}
	return m
}

// validCitations 返回 citations 中确实存在的 Segment ID（去重保序）。
func validCitations(citations []string, segs map[string]Segment) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range citations {
		c = strings.TrimSpace(c)
		if _, ok := segs[c]; ok && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// normalize 规范化空白用于逐字校验（去掉首尾空白，压缩连续空白）。
func normalize(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// quoteVerbatim 金句逐字校验：规范化后的金句必须是规范化后片段文本的子串。
func quoteVerbatim(quote string, citations []string, segs map[string]Segment) bool {
	q := normalize(quote)
	if q == "" {
		return false
	}
	for _, c := range citations {
		seg, ok := segs[c]
		if !ok {
			continue
		}
		if strings.Contains(normalize(seg.Text), q) {
			return true
		}
	}
	return false
}

// ValidateCard 校验并清洗 KnowledgeCard（ADR-0008 / Roadmap Phase 4）。
//
// 规则：
//   - 每条 Citation 必须是 segments 中真实存在的 Segment.ID（时间范围由程序解析）。
//   - 金句 text 必须逐字（规范化空白后）来自被引用片段；校验失败的金句被省略。
//   - summary/keyPoints/chapters 只保留带有效 Citation 的项；全部无效时报错（拒绝保存）。
//   - title/summary 缺失或全部内容无效时报错，调用方应重试。
//
// 返回清洗后的卡片；错误时返回 ErrNoValidCitations。
func ValidateCard(card *KnowledgeCard, segments []Segment) (*KnowledgeCard, error) {
	if card == nil {
		return nil, &ErrNoValidCitations{Detail: "卡片为空"}
	}
	segs := segmentIndex(segments)
	cleaned := &KnowledgeCard{Title: strings.TrimSpace(card.Title), Tags: card.Tags, SuggestedQuestions: card.SuggestedQuestions}
	summary, err := validateCardSummary(card.Summary, segs)
	if err != nil {
		return nil, err
	}
	cleaned.Summary = summary
	cleaned.KeyPoints = cleanCardKeyPoints(card.KeyPoints, segs)
	if len(cleaned.KeyPoints) == 0 {
		return nil, &ErrNoValidCitations{Detail: "keyPoints 全部缺少有效 Citation"}
	}
	cleaned.Chapters = cleanCardChapters(card.Chapters, segs)
	if len(cleaned.Chapters) == 0 {
		return nil, &ErrNoValidCitations{Detail: "chapters 全部缺少有效 Citation"}
	}
	cleaned.Quotes = cleanCardQuotes(card.Quotes, segs)
	cleaned.Mentions = cleanCardMentions(card.Mentions, segs)
	if cleaned.Title == "" {
		return nil, &ErrNoValidCitations{Detail: "title 为空"}
	}
	return cleaned, nil
}

func validateCardSummary(summary CitedText, segs map[string]Segment) (CitedText, error) {
	citations := validCitations(summary.Citations, segs)
	if strings.TrimSpace(summary.Text) == "" || len(citations) == 0 {
		return CitedText{}, &ErrNoValidCitations{Detail: "summary 必须包含有效 Citation"}
	}
	return CitedText{Text: strings.TrimSpace(summary.Text), Citations: citations}, nil
}

func cleanCardKeyPoints(keyPoints []KeyPoint, segs map[string]Segment) []KeyPoint {
	cleaned := make([]KeyPoint, 0, len(keyPoints))
	for _, keyPoint := range keyPoints {
		citations := validCitations(keyPoint.Citations, segs)
		if strings.TrimSpace(keyPoint.Content) == "" || len(citations) == 0 {
			continue
		}
		cleaned = append(cleaned, KeyPoint{Content: strings.TrimSpace(keyPoint.Content), Description: strings.TrimSpace(keyPoint.Description), Citations: citations})
	}
	return cleaned
}

func cleanCardChapters(chapters []Chapter, segs map[string]Segment) []Chapter {
	cleaned := make([]Chapter, 0, len(chapters))
	for _, chapter := range chapters {
		citations := validCitations(chapter.Citations, segs)
		if strings.TrimSpace(chapter.Title) == "" || len(citations) == 0 {
			continue
		}
		cleaned = append(cleaned, Chapter{Title: strings.TrimSpace(chapter.Title), Gist: strings.TrimSpace(chapter.Gist), Citations: citations})
	}
	return cleaned
}

func cleanCardQuotes(quotes []Quote, segs map[string]Segment) []Quote {
	cleaned := make([]Quote, 0, len(quotes))
	for _, quote := range quotes {
		citations := validCitations(quote.Citations, segs)
		if strings.TrimSpace(quote.Text) == "" || len(citations) == 0 || !quoteVerbatim(quote.Text, citations, segs) {
			continue
		}
		cleaned = append(cleaned, Quote{Text: strings.TrimSpace(quote.Text), Citations: citations})
	}
	return cleaned
}

func cleanCardMentions(mentions []Mention, segs map[string]Segment) []Mention {
	var cleaned []Mention
	seen := map[string]bool{}
	for _, m := range mentions {
		name := strings.TrimSpace(m.Name)
		citations := validCitations(m.Citations, segs)
		if name == "" || len(citations) == 0 {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		kind := strings.TrimSpace(strings.ToLower(m.Kind))
		switch kind {
		case "book", "person", "tool", "concept":
		default:
			kind = "concept"
		}
		cleaned = append(cleaned, Mention{Name: name, Kind: kind, Note: strings.TrimSpace(m.Note), Citations: citations})
	}
	return cleaned
}

// MergedSegments 返回碎片合并后的派生视图，随转录一起保存，供阅读与后续降本使用。
// 原始 Segments 不变：证据身份、既有 Citation 与历史版本继续指向原始 Segment；
// 派生分段的 SourceIDs 指回被合并的原始 Segment，便于从派生文本回到原证据。
// 分析类任务仍使用原始 Segments：逐字金句校验要求引用能精确落到单条原文分段，
// 换成派生 ID 会让引用指向不同文本。
func MergedSegments(segments []Segment) []Segment {
	if len(segments) <= 1 {
		return nil
	}
	merged := CoalesceMicroSegments(segments)
	if len(merged) == len(segments) {
		return nil // 没有可合并的碎片：不产生冗余派生副本
	}
	return merged
}

// CoalesceMicroSegments 将 Whisper 产生的极短碎片句合并为自然语义句，并重新分配连续稳定 Segment ID。
// 仅合并同说话人、间隔不超过 0.5 秒、当前未以句末标点结尾、且合并后不超过 80 字符与 18 秒的相邻短句。
// 合并后的分段通过 SourceIDs 保留被合并原始分段 ID；未合并分段保持原 ID 与 SourceIDs 为空。
func CoalesceMicroSegments(segments []Segment) []Segment {
	if len(segments) <= 1 {
		return segments
	}
	out := make([]Segment, 0, len(segments))
	for _, seg := range segments {
		seg.Text = strings.TrimSpace(seg.Text)
		if seg.Text == "" {
			continue
		}
		if len(seg.SourceIDs) == 0 {
			seg.SourceIDs = []string{seg.ID}
		}
		if len(out) > 0 {
			prev := &out[len(out)-1]
			prevRunes := len([]rune(prev.Text))
			curRunes := len([]rune(seg.Text))
			gap := seg.Start - prev.End
			if prev.Speaker == seg.Speaker && gap >= -0.05 && gap <= 0.5 &&
				(prevRunes < 20 || (prev.End-prev.Start) < 3.5) &&
				!endsWithSentencePunct(prev.Text) &&
				prevRunes+curRunes <= 80 &&
				(seg.End-prev.Start) <= 18.0 {
				sep := ""
				if needsSpaceJoin(prev.Text, seg.Text) {
					sep = " "
				}
				prev.Text = prev.Text + sep + seg.Text
				if seg.End > prev.End {
					prev.End = seg.End
				}
				prev.SourceIDs = appendUnique(prev.SourceIDs, seg.SourceIDs...)
				continue
			}
		}
		out = append(out, seg)
	}
	for i := range out {
		out[i].ID = fmt.Sprintf("seg-%04d", i+1)
	}
	return out
}

func endsWithSentencePunct(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	runes := []rune(s)
	switch runes[len(runes)-1] {
	case '.', '!', '?', ';', '。', '！', '？', '；', '…':
		return true
	}
	return false
}

func needsSpaceJoin(a, b string) bool {
	ra, rb := []rune(strings.TrimSpace(a)), []rune(strings.TrimSpace(b))
	if len(ra) == 0 || len(rb) == 0 {
		return false
	}
	last, first := ra[len(ra)-1], rb[0]
	return last < 128 && first < 128
}

// ResolveCitationRange 把一条 Citation 解析为时间范围（程序计算，ADR-0008）。
func ResolveCitationRange(citation string, segments []Segment) (start, end float64, ok bool) {
	for _, s := range segments {
		if s.ID == citation {
			return s.Start, s.End, true
		}
	}
	return 0, 0, false
}

// ResolveReferenceRange 把一组 Reference（Segment ID 列表）解析为聚合时间范围
// min(start)–max(end)（程序计算，ADR-0018 R1）。
// 与 ResolveCitationRange 对偶：Reference 不声称逐字忠实，但时间范围仍由程序从 Segment 解析，
// 保证所引用的时间点真实存在（AI 不得自行估算）。
func ResolveReferenceRange(references []string, segments []Segment) (start, end float64) {
	first := true
	for _, ref := range references {
		for _, s := range segments {
			if s.ID == ref {
				if first || s.Start < start {
					start = s.Start
				}
				if first || s.End > end {
					end = s.End
				}
				first = false
				break
			}
		}
	}
	return start, end
}

// ResolveCitationSpan 把一组 Citation（Segment ID 列表）解析为聚合时间范围
// min(start)–max(end)（程序计算，ADR-0008）。返回 (start, end, ok)；ok=false 表示无有效引用。
//
// 这是 Citation 多片段 span 的统一实现，供 HTTP 层与 Markdown 渲染共用，
// 消除此前散落在 internal/server 与 internal/markdown 的重复实现。
// 对偶的单片段解析见 ResolveCitationRange；Reference 的多片段解析见 ResolveReferenceRange。
func ResolveCitationSpan(citations []string, segments []Segment) (start, end float64, ok bool) {
	if len(citations) == 0 {
		return 0, 0, false
	}
	first := true
	for _, c := range citations {
		s, e, singleOK := ResolveCitationRange(c, segments)
		if !singleOK {
			continue
		}
		if first || s < start {
			start = s
		}
		if first || e > end {
			end = e
		}
		first = false
	}
	return start, end, !first
}
