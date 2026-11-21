// Package markdown 生成确定性、Obsidian 友好的 KnowledgeNote Markdown（Roadmap Phase 5）。
// 信息分层（ADR-0018）：CitedDerivative（摘要/要点/章节区间/金句）挂 Citation，逐字可核验；
// GeneratedDerivative（Gist 等讲解）挂 Reference，明确标注 AI 生成、非原文。两种块视觉可区分。
package markdown

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/woyin/orangecast/internal/provider"
)

// GeneratedBlock 一个待下沉的 GeneratedDerivative 块（ADR-0018 R4）。
// 由 Paraphrase 或 Owner 手选的 StudyChat 回答构成；下沉到 KnowledgeNote 时
// 明确标注为 AI 讲解、非原文，并挂 Reference 链接（?ref=），与 Citation 块视觉区分。
type GeneratedBlock struct {
	Kind       string   // "paraphrase" | "studychat"（用于块标题说明）
	Body       string   // AI 讲解文本（非逐字原文）
	References []string // Reference 指向的 Segment ID（时间范围由程序解析）
}

// Input 渲染 KnowledgeNote Markdown 所需的全部输入。
// Card 必须已通过 ValidateCard（含有效 Citation）；Segments 来自当前转录版本。
type Input struct {
	Card            *provider.KnowledgeCard // 已验证（含有效 Citation）
	Segments        []provider.Segment      // 当前转录版本段（解析 Citation/Reference 时间范围）
	SourceType      string
	SourceID        string
	Title           string           // 标题（优先卡片标题，回退 source 标题）
	BaseURL         string           // 实例公开 URL，用于 Citation/Reference 链接
	GeneratedAt     string           // 渲染时间（可注入以便 golden test 确定性）
	GeneratedBlocks []GeneratedBlock // 可选：下沉的 GeneratedDerivative 块（ADR-0018 R4）
	// OwnerNoteBlocks 可选：Owner 笔记（K04）。来源笔记走 Citation 跳转（?t=），
	// 个人理解走 Reference 跳转（?ref=）并明确标注为个人文本——不伪装为来源主张。
	OwnerNoteBlocks []OwnerNoteBlock
	// ExcerptBlocks 可选：收听时保存的逐字原文片段（Snip / learning_excerpts）。
	ExcerptBlocks []ExcerptBlock
	// PracticeBlocks 可选：本来源下的自我检验练习问题（问题挂 Citation，提示标为非原文）。
	PracticeBlocks []PracticeBlock
	// CardVersion / TranscriptVersion 是本次导出所依据的真实版本号，写入 frontmatter，
	// 让导出的 Markdown 能回跳并核对它是从哪一版卡片与转录生成的（0 表示未知，不写）。
	CardVersion       int
	TranscriptVersion int
}

// ExcerptBlock 表示一条随听保存的逐字片段（Snip）。
// VerbatimText 必须来自该片段自己的冻结快照，不得用复用 Segment ID 的当前转录代替。
type ExcerptBlock struct {
	StartSeconds float64
	EndSeconds   float64
	VerbatimText string
	Note         string
	SegmentIDs   []string
	// Evidence 是证据身份说明（例如“转录快照 v1（历史；当前 v2）”）。
	// EvidenceURL 指向冻结快照的证据页，保证历史版本可回跳；都为空时不渲染证据行。
	Evidence    string
	EvidenceURL string
	// SnapshotID 是这条片段冻结时所依据的快照标识（供外部同步构造证据链接）。
	SnapshotID string
}

// PracticeBlock 表示一条自我检验练习问题。
type PracticeBlock struct {
	Prompt     string
	AnswerHint string
	Citations  []string
}

// OwnerNoteBlock 一条 Owner 笔记的导出块。
type OwnerNoteBlock struct {
	AnchorURL     string
	AnchorVersion int
	Kind          string // source_note | owner_reflection
	Body          string
	Citations     []string
	References    []string
	Revision      int
}

// Render 生成 KnowledgeNote Markdown。确定性：字段顺序固定、标签排序、时间格式化固定。
func Render(in Input) (string, error) {
	if in.Card == nil {
		return "", fmt.Errorf("card 不能为空")
	}
	var b strings.Builder
	title := in.Title
	if title == "" {
		title = in.Card.Title
	}
	tags := writeFrontmatter(&b, in, title)
	fmt.Fprintf(&b, "# %s\n\n", title)
	writeSummary(&b, in)
	writeKeyPoints(&b, in)
	writeChapters(&b, in)
	writeQuotes(&b, in)
	writeMentions(&b, in)
	writeTags(&b, tags)
	writeExcerptBlocks(&b, in)
	writePracticeBlocks(&b, in)
	writeGeneratedBlocks(&b, in)
	writeOwnerNoteBlocks(&b, in)

	return b.String(), nil
}

func writeFrontmatter(b *strings.Builder, in Input, title string) []string {
	b.WriteString("---\n")
	fmt.Fprintf(b, "title: %s\n", frontmatterValue(title))
	fmt.Fprintf(b, "source_type: %s\n", frontmatterValue(in.SourceType))
	fmt.Fprintf(b, "source_id: %s\n", frontmatterValue(in.SourceID))
	if in.GeneratedAt != "" {
		fmt.Fprintf(b, "generated_at: %s\n", frontmatterValue(in.GeneratedAt))
	}
	if in.CardVersion > 0 {
		fmt.Fprintf(b, "card_version: %d\n", in.CardVersion)
	}
	if in.TranscriptVersion > 0 {
		fmt.Fprintf(b, "transcript_version: %d\n", in.TranscriptVersion)
	}
	tags := append([]string(nil), in.Card.Tags...)
	sort.Strings(tags)
	if len(tags) > 0 {
		quoted := make([]string, 0, len(tags))
		for _, tag := range tags {
			quoted = append(quoted, `"`+tag+`"`)
		}
		fmt.Fprintf(b, "tags: [%s]\n", strings.Join(quoted, ", "))
	}
	b.WriteString("---\n\n")
	return tags
}

func writeSummary(b *strings.Builder, in Input) {
	if strings.TrimSpace(in.Card.Summary.Text) == "" {
		return
	}
	b.WriteString("## 摘要\n\n")
	fmt.Fprintf(b, "%s %s\n\n", in.Card.Summary.Text, citationLinks(in.SourceType, in.SourceID, in.BaseURL, in.Card.Summary.Citations, in.Segments))
	b.WriteString("> AI 归纳·非原文；引用可回原文核验。\n\n")
}

func writeKeyPoints(b *strings.Builder, in Input) {
	if len(in.Card.KeyPoints) == 0 {
		return
	}
	b.WriteString("## 关键要点（AI 归纳·非原文）\n\n")
	for _, keyPoint := range in.Card.KeyPoints {
		line := "- **" + keyPoint.Content + "**"
		if keyPoint.Description != "" {
			line += "：" + keyPoint.Description
		}
		line += " " + citationLinks(in.SourceType, in.SourceID, in.BaseURL, keyPoint.Citations, in.Segments)
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")
}

func writeChapters(b *strings.Builder, in Input) {
	if len(in.Card.Chapters) == 0 {
		return
	}
	b.WriteString("## 章节\n\n")
	for _, chapter := range in.Card.Chapters {
		start, end, ok := provider.ResolveCitationSpan(chapter.Citations, in.Segments)
		timeRange := ""
		if ok {
			timeRange = fmt.Sprintf("（%s – %s）", fmtTime(start), fmtTime(end))
		}
		fmt.Fprintf(b, "> [!quote] 原文 · %s%s\n", chapter.Title, timeRange)
		if links := citationLinks(in.SourceType, in.SourceID, in.BaseURL, chapter.Citations, in.Segments); links != "" {
			b.WriteString("> " + links + "\n")
		}
		b.WriteString("\n")
		if chapter.Gist != "" {
			b.WriteString(generatedCallout(chapter.Gist, referenceLinks(in.SourceType, in.SourceID, in.BaseURL, chapter.Citations, in.Segments)))
		}
	}
}

func writeQuotes(b *strings.Builder, in Input) {
	if len(in.Card.Quotes) == 0 {
		return
	}
	b.WriteString("## 金句\n\n")
	for _, quote := range in.Card.Quotes {
		fmt.Fprintf(b, "> [!quote] 原文\n> %s\n", quote.Text)
		if links := citationLinks(in.SourceType, in.SourceID, in.BaseURL, quote.Citations, in.Segments); links != "" {
			b.WriteString("> " + links + "\n")
		}
		b.WriteString("\n")
	}
}

func writeMentions(b *strings.Builder, in Input) {
	if len(in.Card.Mentions) == 0 {
		return
	}
	b.WriteString("## 提及物与概念\n\n")
	for _, m := range in.Card.Mentions {
		line := "- **" + m.Name + "**"
		if m.Kind != "" {
			line += "（" + m.Kind + "）"
		}
		if m.Note != "" {
			line += "：" + m.Note
		}
		if links := citationLinks(in.SourceType, in.SourceID, in.BaseURL, m.Citations, in.Segments); links != "" {
			line += " " + links
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")
}

func writeTags(b *strings.Builder, tags []string) {
	if len(tags) == 0 {
		return
	}
	b.WriteString("## 标签\n\n")
	for _, tag := range tags {
		fmt.Fprintf(b, "`%s` ", tag)
	}
	b.WriteString("\n")
}

func writeExcerptBlocks(b *strings.Builder, in Input) {
	if len(in.ExcerptBlocks) == 0 {
		return
	}
	b.WriteString("\n## 随听片段（Snip）\n\n")
	for _, ex := range in.ExcerptBlocks {
		fmt.Fprintf(b, "> [!quote] 原文片段（%s – %s）\n", fmtTime(ex.StartSeconds), fmtTime(ex.EndSeconds))
		if strings.TrimSpace(ex.VerbatimText) != "" {
			b.WriteString("> " + strings.ReplaceAll(strings.TrimSpace(ex.VerbatimText), "\n", "\n> ") + "\n")
		}
		if strings.TrimSpace(ex.Note) != "" {
			b.WriteString("> 个人备注（非原文）：" + strings.ReplaceAll(strings.TrimSpace(ex.Note), "\n", " ") + "\n")
		}
		if ex.Evidence != "" {
			evidenceLine := "> 证据：" + ex.Evidence
			if ex.EvidenceURL != "" {
				evidenceLine += " · [回原文版本](" + ex.EvidenceURL + ")"
			}
			b.WriteString(evidenceLine + "\n")
		}
		if links := citationLinks(in.SourceType, in.SourceID, in.BaseURL, ex.SegmentIDs, in.Segments); links != "" {
			b.WriteString("> " + links + "\n")
		}
		b.WriteString("\n")
	}
}

func writePracticeBlocks(b *strings.Builder, in Input) {
	if len(in.PracticeBlocks) == 0 {
		return
	}
	b.WriteString("\n## 练习问题（自我检验）\n\n")
	for i, q := range in.PracticeBlocks {
		line := fmt.Sprintf("%d. **%s**", i+1, strings.TrimSpace(q.Prompt))
		if links := citationLinks(in.SourceType, in.SourceID, in.BaseURL, q.Citations, in.Segments); links != "" {
			line += " " + links
		}
		b.WriteString(line + "\n")
		if strings.TrimSpace(q.AnswerHint) != "" {
			b.WriteString("   - *AI 提示（非原文）*：" + strings.TrimSpace(q.AnswerHint) + "\n")
		}
	}
	b.WriteString("\n")
}

// writeOwnerNoteBlocks 渲染 Owner 笔记（K04）：两类身份分别标注并保留引用/参考
// 跳转与个人文本，可回溯到来源位置。
func writeOwnerNoteBlocks(b *strings.Builder, in Input) {
	if len(in.OwnerNoteBlocks) == 0 {
		return
	}
	b.WriteString("\n## Owner 笔记\n\n")
	for _, n := range in.OwnerNoteBlocks {
		if n.Kind == "source_note" {
			b.WriteString("> [!quote] 原文笔记（SourceNote，带 Citation 可核验）\n")
			b.WriteString("> " + strings.ReplaceAll(n.Body, "\n", "\n> ") + "\n")
			if links := citationLinks(in.SourceType, in.SourceID, in.BaseURL, n.Citations, in.Segments); links != "" && n.AnchorURL == "" {
				b.WriteString("> 引用：" + links + "\n")
			}
		} else {
			b.WriteString("> [!note] 我的理解（OwnerReflection，个人文本，非原文）\n")
			b.WriteString("> " + strings.ReplaceAll(n.Body, "\n", "\n> ") + "\n")
			if links := referenceLinks(in.SourceType, in.SourceID, in.BaseURL, n.References, in.Segments); links != "" && n.AnchorURL == "" {
				b.WriteString("> 参考：" + links + "\n")
			}
		}
		if n.AnchorURL != "" {
			fmt.Fprintf(b, "> 记录位置：[冻结依据 v%d](%s)\n", n.AnchorVersion, n.AnchorURL)
		} else if n.AnchorVersion > 0 {
			fmt.Fprintf(b, "> 记录依据：来源版本 v%d\n", n.AnchorVersion)
		}
		b.WriteString("\n")
	}
}

func writeGeneratedBlocks(b *strings.Builder, in Input) {
	if len(in.GeneratedBlocks) == 0 {
		return
	}
	b.WriteString("## AI 讲解（非原文）\n\n")
	b.WriteString("> 以下内容由 AI 重新组织生成，**参考**自原音频片段，但**不是逐字原文**，不可当作原话核验。\n\n")
	for _, block := range in.GeneratedBlocks {
		label := "AI 讲解·非原文"
		if block.Kind != "" {
			label = "AI 讲解·非原文（" + block.Kind + "）"
		}
		b.WriteString(generatedCalloutBody(block.Body, label, referenceLinks(in.SourceType, in.SourceID, in.BaseURL, block.References, in.Segments)))
	}
}

// citationLinks 生成 Citation 链接列表（程序解析时间范围，ADR-0008）。
func citationLinks(sourceType, sourceID, baseURL string, citations []string, segments []provider.Segment) string {
	var links []string
	for _, c := range citations {
		start, _, ok := provider.ResolveCitationRange(c, segments)
		if !ok {
			continue
		}
		// 链接到实例的 Source 页并定位到确定时间点
		url := fmt.Sprintf("%s/sources/%s/%s?t=%s#seg-%s",
			strings.TrimSuffix(baseURL, "/"), sourceType, sourceID, strconv.FormatFloat(start, 'f', 1, 64), c)
		links = append(links, fmt.Sprintf("[⏱ %s](%s)", fmtTime(start), url))
	}
	if len(links) == 0 {
		return ""
	}
	return "(" + strings.Join(links, " ") + ")"
}

// generatedCalloutBody 生成带自定义标签的 GeneratedDerivative callout 块（下沉用，R4）。
func generatedCalloutBody(body, label, links string) string {
	var b strings.Builder
	b.WriteString("> [!ai-generated] " + label + "\n")
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		b.WriteString("> " + line + "\n")
	}
	if links != "" {
		b.WriteString("> " + links + "\n")
	}
	b.WriteString("\n")
	return b.String()
}

// referenceLinks 生成 Reference 链接列表（GeneratedDerivative，ADR-0018）。
// 与 citationLinks 对偶：锚点文字用"参考"，URL 用 ?ref= 区分于 Citation 的 ?t=，
// 避免参考关系伪装成可核验的引用。时间范围仍由程序从 Segment 解析。
func referenceLinks(sourceType, sourceID, baseURL string, references []string, segments []provider.Segment) string {
	var links []string
	for _, c := range references {
		start, _, ok := provider.ResolveCitationRange(c, segments)
		if !ok {
			continue
		}
		url := fmt.Sprintf("%s/sources/%s/%s?ref=%s#seg-%s",
			strings.TrimSuffix(baseURL, "/"), sourceType, sourceID, strconv.FormatFloat(start, 'f', 1, 64), c)
		links = append(links, fmt.Sprintf("[参考 %s](%s)", fmtTime(start), url))
	}
	if len(links) == 0 {
		return ""
	}
	return "(" + strings.Join(links, " ") + ")"
}

// generatedCallout 生成一个 GeneratedDerivative callout 块（双层标注，R4）。
// Obsidian 渲染为彩色框；首行文字前缀兜底，保证非 Obsidian 渲染器也能识别类别。
// links 为已生成的参考链接串（可为空）。
func generatedCallout(body, links string) string {
	var b strings.Builder
	b.WriteString("> [!ai-generated] AI 讲解·非原文\n")
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		b.WriteString("> " + line + "\n")
	}
	if links != "" {
		b.WriteString("> " + links + "\n")
	}
	b.WriteString("\n")
	return b.String()
}

// fmtTime 秒 → m:ss 或 h:mm:ss。
func fmtTime(sec float64) string {
	total := int(sec)
	h := total / 3600
	m := (total % 3600) / 60
	s := total % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

// frontmatterValue 转义 frontmatter 值：含特殊字符时加引号并转义内部引号/反斜杠。
func frontmatterValue(v string) string {
	if v == "" {
		return `""`
	}
	needsQuote := strings.ContainsAny(v, ":#\"'{}[]&*!|>%`\\\n\t") || strings.HasPrefix(v, " ")
	if !needsQuote {
		return v
	}
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v)
	return `"` + escaped + `"`
}
