// analysis_reduce.go 整集重点归并（K01 / ADR-0024 §5）。
// 保留已有分窗分析；在分窗之上增加有输入上限的归并步骤：候选文本超限时分层归并，
// 不再无上限发送整集。归并只使用候选与必要证据；输出经 ValidateReducedCard 校验——
// 引用不存在的候选、丢掉整窗必要证据时失败可见。Groq 与 OpenAI 两条路径共用本契约。
package provider

import (
	"context"
	"fmt"
	"strings"
)

// AnalysisReduceFunc 执行一次模型归并：输入候选卡的文本化描述，输出整集卡与用量。
type AnalysisReduceFunc func(ctx context.Context, candidatesText string) (*KnowledgeCard, TaskUsage, error)

// ReduceOptions 归并选项。
type ReduceOptions struct {
	// MaxInputChars 单次归并输入的字符上限；<=0 表示不限制（仍受单窗预算约束）。
	MaxInputChars int
	// MaxKeyPoints 归并结果的要点上限；<=0 表示不限制。归并输出超过上限时截断，
	// 让"数量由价值决定"真正受控，而不是依赖模型自觉。
	MaxKeyPoints int
}

// ReduceKnowledgeCards 整集归并入口（K01）。
// 单窗直接返回（零额外调用）；多窗经模型归并并聚合用量；输入超限自动分层。
func ReduceKnowledgeCards(ctx context.Context, cards []*KnowledgeCard, reducer AnalysisReduceFunc, opts ReduceOptions) (*KnowledgeCard, TaskUsage, error) {
	if len(cards) == 0 {
		return nil, TaskUsage{}, fmt.Errorf("归并输入为空")
	}
	if len(cards) == 1 {
		return cards[0], TaskUsage{}, nil
	}
	if reducer == nil {
		return nil, TaskUsage{}, fmt.Errorf("缺少归并 reducer")
	}
	usage := TaskUsage{}
	reduced, u, err := reduceLayer(ctx, cards, reducer, opts)
	usage.InputUnits += u.InputUnits
	usage.OutputUnits += u.OutputUnits
	usage.RetryCount += u.RetryCount
	if err != nil {
		return nil, usage, err
	}
	if reduced != nil && opts.MaxKeyPoints > 0 && len(reduced.KeyPoints) > opts.MaxKeyPoints {
		reduced.KeyPoints = reduced.KeyPoints[:opts.MaxKeyPoints]
	}
	return reduced, usage, nil
}

// reduceLayer 对所有分组使用同一输入上限。必要时先压缩单张候选，
// 若下一层仍无法合并任意两张则停止，避免重复付费且不改变输入。
func reduceLayer(ctx context.Context, cards []*KnowledgeCard, reducer AnalysisReduceFunc, opts ReduceOptions) (*KnowledgeCard, TaskUsage, error) {
	var usage TaskUsage
	compacted := false
	for depth := 1; ; depth++ {
		groups := partitionByLimit(cards, opts.MaxInputChars)
		texts := make([]string, 0, len(groups))
		for _, group := range groups {
			text := buildCandidatesText(group)
			if opts.MaxInputChars > 0 && len(text) > opts.MaxInputChars {
				return nil, usage, fmt.Errorf("归并无法收敛：第 %d 层单张候选 %d 字节超过上限 %d", depth, len(text), opts.MaxInputChars)
			}
			texts = append(texts, text)
		}
		if compacted && len(groups) == len(cards) {
			return nil, usage, fmt.Errorf("归并无法收敛：第 %d 层压缩后仍无法合并候选", depth)
		}
		compacted = len(groups) == len(cards)
		next := make([]*KnowledgeCard, 0, len(groups))
		for i, text := range texts {
			if err := ctx.Err(); err != nil {
				return nil, usage, err
			}
			card, u, err := reducer(ctx, text)
			usage.InputUnits += u.InputUnits
			usage.OutputUnits += u.OutputUnits
			usage.RetryCount += u.RetryCount
			if err != nil {
				return nil, usage, fmt.Errorf("第 %d 层第 %d 组归并: %w", depth, i+1, err)
			}
			if len(groups) == 1 {
				return card, usage, nil
			}
			if card == nil {
				return nil, usage, fmt.Errorf("第 %d 层第 %d 组未返回候选卡", depth, i+1)
			}
			next = append(next, card)
		}
		cards = next
	}
}

// partitionByLimit 按原顺序检查实际请求大小，单张超限由归并入口报告。
func partitionByLimit(cards []*KnowledgeCard, limit int) [][]*KnowledgeCard {
	if limit <= 0 || len(cards) <= 1 {
		return [][]*KnowledgeCard{cards}
	}
	var groups [][]*KnowledgeCard
	start := 0
	for i := 1; i < len(cards); i++ {
		if len(buildCandidatesText(cards[start:i+1])) > limit {
			groups = append(groups, cards[start:i])
			start = i
		}
	}
	return append(groups, cards[start:])
}

// mergeReducedCard 把归并结果与确定性候选拼接合并（K01）：
// 归并只负责摘要与要点，章节、逐字金句、提及物、问题与标签来自确定性拼接，
// 归并输出为空的字段不得清空这些内容。归并给出的非空字段覆盖对应字段。
func mergeReducedCard(reduced, deterministic *KnowledgeCard) *KnowledgeCard {
	if reduced == nil {
		return deterministic
	}
	if deterministic == nil {
		return reduced
	}
	out := &KnowledgeCard{}
	out.Title = strings.TrimSpace(reduced.Title)
	if out.Title == "" {
		out.Title = deterministic.Title
	}
	out.Summary = reduced.Summary
	if strings.TrimSpace(out.Summary.Text) == "" {
		out.Summary = deterministic.Summary
	}
	out.KeyPoints = reduced.KeyPoints
	if len(out.KeyPoints) == 0 {
		out.KeyPoints = deterministic.KeyPoints
	}
	out.Tags = deterministic.Tags
	out.Chapters = deterministic.Chapters
	out.Quotes = deterministic.Quotes
	out.Mentions = deterministic.Mentions
	out.SuggestedQuestions = deterministic.SuggestedQuestions
	return out
}

// buildCandidatesText 把候选卡序列化为归并输入（带窗口号与引用，供模型与审计）。
func buildCandidatesText(cards []*KnowledgeCard) string {
	var sb strings.Builder
	for i, c := range cards {
		if c == nil {
			continue
		}
		fmt.Fprintf(&sb, "【窗口 %d】标题：%s\n摘要：%s（引用：%s）\n", i+1, c.Title, c.Summary.Text, strings.Join(c.Summary.Citations, ","))
		for _, kp := range c.KeyPoints {
			fmt.Fprintf(&sb, "观点：%s / %s（引用：%s）\n", kp.Content, kp.Description, strings.Join(kp.Citations, ","))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// ValidateReducedCard 校验归并输出没有越界（K01，失败可见）：
//  1. 归并卡的全部引用必须 ⊆ 输入候选的引用并集（引用不存在的候选 → 失败）；
//  2. 每个输入窗口若带有引用证据，归并结果必须至少保留该窗口的一条引用
//     （整窗必要证据被丢弃 → 失败）；
//  3. 金句逐字与引用存在性由既有 ValidateCard 在调用方兜底。
func ValidateReducedCard(reduced *KnowledgeCard, inputs []*KnowledgeCard) []error {
	inputCitations := map[string]bool{}
	windowOfCitation := map[string][]int{}
	for wi, c := range inputs {
		if c == nil {
			continue
		}
		hasCitation := false
		for _, cite := range c.Summary.Citations {
			inputCitations[cite] = true
			windowOfCitation[cite] = append(windowOfCitation[cite], wi)
			hasCitation = true
		}
		for _, kp := range c.KeyPoints {
			for _, cite := range kp.Citations {
				inputCitations[cite] = true
				windowOfCitation[cite] = append(windowOfCitation[cite], wi)
				hasCitation = true
			}
		}
		if hasCitation {
			windowOfCitation[fmt.Sprintf("window:%d", wi)] = []int{wi} // 窗口存在标记
		}
	}
	var errs []error
	reducedCitations := map[string]bool{}
	add := func(cites []string) {
		for _, c := range cites {
			reducedCitations[c] = true
			if !inputCitations[c] {
				errs = append(errs, fmt.Errorf("归并引用了候选中不存在的 %q", c))
			}
		}
	}
	add(reduced.Summary.Citations)
	for _, kp := range reduced.KeyPoints {
		add(kp.Citations)
	}
	// 归并输出若带出章节/金句/提及物，其引用同样不得越界（这些字段通常由程序保留，
	// 但模型仍可能输出，越界必须失败可见而不是被静默保留）。
	for _, ch := range reduced.Chapters {
		add(ch.Citations)
	}
	for _, q := range reduced.Quotes {
		add(q.Citations)
	}
	for _, m := range reduced.Mentions {
		add(m.Citations)
	}
	// 每个带证据的输入窗口至少保留一条引用。
	coveredWindows := map[int]bool{}
	for c := range reducedCitations {
		for _, wi := range windowOfCitation[c] {
			coveredWindows[wi] = true
		}
	}
	for wi, c := range inputs {
		if c == nil {
			continue
		}
		hasEvidence := len(c.Summary.Citations) > 0
		for _, kp := range c.KeyPoints {
			if len(kp.Citations) > 0 {
				hasEvidence = true
			}
		}
		if hasEvidence && !coveredWindows[wi] {
			errs = append(errs, fmt.Errorf("归并丢失窗口 %d 的全部证据引用", wi+1))
		}
	}
	return errs
}
