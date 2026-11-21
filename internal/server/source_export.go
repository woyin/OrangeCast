package server

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/notesync"
)

// handleSourceExport 把当前知识卡片与个人 Snip、两类笔记、练习问题同步到外部工具：
// POST /sources/{type}/{id}/export/readwise | /obsidian | /notion。
// GET /sources/{type}/{id}/export/preview 在外发前逐项列出将发送的个人素材。
// 所有路径都经过路由层的 RequireAuth 与 CSRF 保护；GET 预览不改动任何数据。
func (srv *Server) handleSourceExport(w http.ResponseWriter, r *http.Request) {
	sourceType, sourceID, rest, ok := parseSourcePath(r)
	if !ok || len(rest) < 2 || rest[0] != "export" {
		http.NotFound(w, r)
		return
	}
	target := rest[1]
	if target == "preview" {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		withGenerated := r.URL.Query().Get("with_generated") == "1"
		// target 选择实际导出路径：三条链路的载荷不同，预览必须按各自的真实集合列出。
		previewTarget := r.URL.Query().Get("target")
		switch previewTarget {
		case "", "readwise", "notion", "obsidian":
		default:
			http.Error(w, fmt.Sprintf("未知导出目标 %q；请用 target=readwise、target=notion 或 target=obsidian，省略 target 可查看合并预览", previewTarget), http.StatusBadRequest)
			return
		}
		exp, eerr := srv.buildSourceExport(r.Context(), sourceType, sourceID, withGenerated)
		if eerr != nil {
			http.Error(w, eerr.Msg, eerr.Status)
			return
		}
		body := exportPreview(exp, withGenerated)
		switch previewTarget {
		case "readwise":
			body = readwiseExportPreview(exp, srv.cfg.PublicURL, sourceType, sourceID)
		case "notion":
			body = notionExportPreview(exp, sourceType, sourceID, srv.cfg.PublicURL)
		case "obsidian":
			body = obsidianExportPreview(exp, withGenerated)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(body))
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	back := func(ok bool, msg string) {
		q := url.Values{"export_msg": {msg}}
		if ok {
			q.Set("export_ok", "1")
		}
		http.Redirect(w, r, "/sources/"+string(sourceType)+"/"+sourceID+"?"+q.Encode(), http.StatusSeeOther)
	}
	exp, eerr := srv.buildSourceExport(r.Context(), sourceType, sourceID, r.FormValue("with_generated") == "1")
	if eerr != nil {
		back(false, eerr.Msg)
		return
	}
	switch target {
	case "readwise":
		if srv.readwise == nil || srv.readwise.Token == "" {
			back(false, "未配置 READWISE_TOKEN")
			return
		}
		hs, skipped := readwiseHighlights(exp, srv.cfg.PublicURL, sourceType, sourceID)
		if len(hs) == 0 {
			back(false, "没有可推送的高光")
			return
		}
		res, err := srv.readwise.Push(r.Context(), hs)
		if err != nil {
			// 错误文案已包含已提交条数与重试次数，明确区分“全部失败”和“部分成功”。
			back(false, err.Error())
			return
		}
		msg := "已推送 " + strconv.Itoa(res.Sent) + " 条（共 " + strconv.Itoa(res.Batches) + " 批"
		if res.Retries > 0 {
			msg += "；限流/错误重试 " + strconv.Itoa(res.Retries) + " 次"
		}
		if skipped > 0 {
			msg += "；" + strconv.Itoa(skipped) + " 条 Snip 因快照失效未推送（见导出预览）"
		}
		back(true, msg+"）到 Readwise，含金句、AI 要点、Snip 与个人笔记")
	case "obsidian":
		if srv.cfg.ObsidianExportDir == "" {
			back(false, "未配置 OBSIDIAN_EXPORT_DIR")
			return
		}
		p, err := notesync.WriteObsidianSource(srv.cfg.ObsidianExportDir, string(sourceType), sourceID, exp.Title, exp.Markdown)
		if err != nil {
			back(false, "写入 Obsidian 失败："+err.Error())
			return
		}
		back(true, "已写入 Obsidian："+filepath.Base(p)+"（同名文件属于其它来源时不覆盖）")
	case "notion":
		if srv.notion == nil || srv.notion.Token == "" || srv.notion.DatabaseID == "" {
			back(false, "未配置 NOTION_TOKEN 或 NOTION_DATABASE_ID")
			return
		}
		res, err := srv.notion.PushPage(r.Context(), notionPageInput(exp, sourceType, sourceID, srv.cfg.PublicURL))
		if err != nil {
			// 分批追加失败时，错误已写明页面链接与已写入块数，避免误以为整页丢失。
			back(false, err.Error())
			return
		}
		back(true, "已在 Notion 新建页面（不自动更新已有页面）："+res.PageURL+"（已写入 "+strconv.Itoa(res.Blocks)+"/"+strconv.Itoa(res.Planned)+" 块）")
	default:
		http.NotFound(w, r)
	}
}

// readwiseHighlights 生成实际推送到 Readwise 的高光集合与因快照失效被跳过的 Snip 数。
// 推送与预览共用这一处，避免“预览说会发、实际却没发”。
func readwiseHighlights(exp *sourceExport, baseURL string, sourceType models.SourceType, sourceID string) ([]notesync.Highlight, int) {
	personal, skipped := personalHighlights(exp)
	return notesync.HighlightsWithPersonal(&exp.Card, exp.Segments, exp.Title, "", baseURL, string(sourceType), sourceID, personal), skipped
}

// notionPageInput 生成实际推送到 Notion 的页面内容；推送与预览共用，保证集合一致。
func notionPageInput(exp *sourceExport, sourceType models.SourceType, sourceID string, baseURL string) notesync.NotionPageInput {
	return notesync.NotionPageInput{
		Title:     exp.Title,
		SourceURL: sourceExportURL(baseURL, sourceType, sourceID),
		Summary:   exp.Card.Summary.Text,
		Quotes:    notionQuotes(exp),
		KeyPoints: notionKeyPoints(exp),
		Snips:     notionSnips(exp),
		Questions: notionQuestions(exp),
		Notes:     notionNotes(exp),
	}
}

// personalHighlights 把 Snip 与两类 Owner 笔记转成带证据身份的 Readwise 条目。
// Snip/来源笔记指向冻结快照证据页，个人理解指向来源页的 ?ref=，不混淆原文与个人推断。
func personalHighlights(exp *sourceExport) ([]notesync.PersonalHighlight, int) {
	var out []notesync.PersonalHighlight
	skipped := 0
	for _, sn := range exp.Snips {
		if strings.TrimSpace(sn.VerbatimText) == "" {
			// 快照失效时没有可推送的原文：不静默丢弃，交由调用方在结果中计数说明。
			skipped++
			continue
		}
		out = append(out, notesync.PersonalHighlight{
			Kind: "snip", Text: sn.VerbatimText, Note: sn.Note, Evidence: sn.Evidence,
			Citations: sn.SegmentIDs, SnapshotID: sn.SnapshotID, StartSeconds: sn.StartSeconds,
		})
	}
	for _, nb := range exp.Notes {
		citations := nb.Citations
		if nb.Kind == "owner_reflection" {
			citations = nb.References
		}
		evidence := ""
		if nb.AnchorVersion > 0 {
			evidence = fmt.Sprintf("来源版本 v%d", nb.AnchorVersion)
		}
		out = append(out, notesync.PersonalHighlight{Kind: nb.Kind, Text: nb.Body, Citations: citations, Evidence: evidence})
	}
	return out, skipped
}

func sourceExportURL(base string, sourceType models.SourceType, sourceID string) string {
	return strings.TrimSuffix(base, "/") + "/sources/" + string(sourceType) + "/" + sourceID
}

func notionQuotes(exp *sourceExport) []string {
	out := make([]string, 0, len(exp.Card.Quotes))
	for _, q := range exp.Card.Quotes {
		out = append(out, q.Text)
	}
	return out
}

func notionKeyPoints(exp *sourceExport) []string {
	out := make([]string, 0, len(exp.Card.KeyPoints))
	for _, k := range exp.Card.KeyPoints {
		line := k.Content
		if k.Description != "" {
			line += "：" + k.Description
		}
		out = append(out, line)
	}
	return out
}

func notionSnips(exp *sourceExport) []string {
	out := make([]string, 0, len(exp.Snips))
	for _, sn := range exp.Snips {
		line := fmt.Sprintf("[%s] %s", clock(sn.StartSeconds), sn.VerbatimText)
		if sn.Evidence != "" {
			line += "（证据：" + sn.Evidence + "）"
		}
		if sn.Note != "" {
			line += "（个人备注，非原文：" + sn.Note + "）"
		}
		out = append(out, line)
	}
	return out
}

func notionQuestions(exp *sourceExport) []string {
	out := make([]string, 0, len(exp.Practice))
	for _, q := range exp.Practice {
		line := strings.TrimSpace(q.Prompt)
		if line == "" {
			continue
		}
		if hint := strings.TrimSpace(q.AnswerHint); hint != "" {
			line += "（提示，AI 非原文：" + hint + "）"
		}
		out = append(out, line)
	}
	return out
}

func notionNotes(exp *sourceExport) []string {
	out := make([]string, 0, len(exp.Notes))
	for _, nb := range exp.Notes {
		prefix := "来源笔记："
		if nb.Kind == "owner_reflection" {
			prefix = "我的理解（非原文）："
		}
		line := prefix + nb.Body
		if nb.AnchorVersion > 0 {
			line += fmt.Sprintf("（来源版本 v%d）", nb.AnchorVersion)
		}
		out = append(out, line)
	}
	return out
}

// exportPreview 在外发前逐项展示将发送的内容：原文、AI 内容、个人素材与各自证据身份。
func exportPreview(exp *sourceExport, withGenerated bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "外发预览：《%s》\n", exp.Title)
	fmt.Fprintf(&b, "依据版本：知识卡片 v%d；转录 v%d\n", exp.CardVersion, exp.TranscriptVersion)
	b.WriteString("目标：Readwise / Obsidian / Notion（任一导出按钮都会发送下列内容）\n\n")
	b.WriteString("原文与 AI 内容：\n")
	fmt.Fprintf(&b, "- 金句 %d 条（逐字原文）\n", len(exp.Card.Quotes))
	fmt.Fprintf(&b, "- 关键要点 %d 条（AI 归纳，非原文）\n", len(exp.Card.KeyPoints))
	summary := "无"
	if strings.TrimSpace(exp.Card.Summary.Text) != "" {
		summary = "有（AI 归纳，非原文）"
	}
	fmt.Fprintf(&b, "- 摘要：%s\n", summary)
	if withGenerated {
		b.WriteString("- AI 讲解块：已显式选择纳入（标为 AI 讲解·非原文）\n")
	} else {
		b.WriteString("- AI 讲解块：不纳入（需显式选择 with_generated=1）\n")
	}
	b.WriteString("\n个人素材（会随导出发送）：\n")
	if len(exp.Snips) == 0 && len(exp.Notes) == 0 && len(exp.Practice) == 0 {
		b.WriteString("- 无\n")
	}
	for i, sn := range exp.Snips {
		fmt.Fprintf(&b, "- Snip %d（逐字原文）%s–%s；证据：%s\n", i+1, clock(sn.StartSeconds), clock(sn.EndSeconds), sn.Evidence)
		fmt.Fprintf(&b, "  原文：%s\n", firstLine(sn.VerbatimText))
		if strings.TrimSpace(sn.Note) != "" {
			fmt.Fprintf(&b, "  个人备注（非原文）：%s\n", firstLine(sn.Note))
		}
	}
	for i, nb := range exp.Notes {
		label := "来源笔记（带引用，可核验）"
		if nb.Kind == "owner_reflection" {
			label = "我的理解（个人文本，非原文）"
		}
		fmt.Fprintf(&b, "- 笔记 %d：%s；来源版本 v%d\n  %s\n", i+1, label, nb.AnchorVersion, firstLine(nb.Body))
	}
	for i, q := range exp.Practice {
		fmt.Fprintf(&b, "- 练习问题 %d（问题原文；提示为 AI 非原文）\n  %s\n", i+1, firstLine(q.Prompt))
	}
	b.WriteString("\n说明：Notion 每次新建一页，不自动更新已有页面。\n")
	b.WriteString("说明：Obsidian 只覆盖本来源自己的同名文件；其它来源的同名笔记不会被覆盖。\n")
	b.WriteString("说明：Readwise 遇到限流或临时错误会重试，结果会显示已提交条数与重试次数。\n")
	return b.String()
}

// readwiseExportPreview 只列出 Readwise 实际会接收的条目：金句、AI 要点、有效 Snip 与两类 Owner 笔记。
// 摘要、练习问题与 AI 讲解块不进入 Readwise；快照失效的 Snip 单列并说明原因。
func readwiseExportPreview(exp *sourceExport, baseURL string, sourceType models.SourceType, sourceID string) string {
	hs, _ := readwiseHighlights(exp, baseURL, sourceType, sourceID)
	var b strings.Builder
	fmt.Fprintf(&b, "外发预览（Readwise）：《%s》\n", exp.Title)
	fmt.Fprintf(&b, "依据版本：知识卡片 v%d；转录 v%d\n", exp.CardVersion, exp.TranscriptVersion)
	b.WriteString("Readwise 只接收高光，按标题+作者+原文去重。\n")
	fmt.Fprintf(&b, "\n将推送 %d 条高光（金句、AI 要点、Snip、两类 Owner 笔记）：\n", len(hs))
	if len(hs) == 0 {
		b.WriteString("- 无（没有可推送的高光）\n")
	}
	for i, h := range hs {
		note := strings.TrimSpace(h.Note)
		if note == "" {
			note = "无备注"
		}
		fmt.Fprintf(&b, "- 高光 %d｜备注：%s｜%s\n", i+1, note, firstLine(h.Text))
		if h.SourceURL != "" {
			fmt.Fprintf(&b, "  链接：%s\n", h.SourceURL)
		}
	}
	var skipped []string
	for i, sn := range exp.Snips {
		if strings.TrimSpace(sn.VerbatimText) != "" {
			continue
		}
		reason := strings.TrimSpace(sn.Evidence)
		if reason == "" {
			reason = "快照失效，无法读取原文"
		}
		skipped = append(skipped, fmt.Sprintf("- Snip %d（%s–%s）：%s", i+1, clock(sn.StartSeconds), clock(sn.EndSeconds), reason))
	}
	if len(skipped) > 0 {
		fmt.Fprintf(&b, "\n跳过 %d 条 Snip（快照失效，没有可推送的原文，未计入上面的高光数）：\n", len(skipped))
		b.WriteString(strings.Join(skipped, "\n") + "\n")
	} else {
		b.WriteString("\n跳过 0 条 Snip：所有 Snip 都有可推送的逐字原文。\n")
	}
	summary := "无摘要"
	if strings.TrimSpace(exp.Card.Summary.Text) != "" {
		summary = "有摘要（不推送）"
	}
	fmt.Fprintf(&b, "\n不推送：%s；练习问题 %d 条；AI 讲解块。\n", summary, len(exp.Practice))
	b.WriteString("说明：Readwise 遇到限流或临时错误会重试，结果会显示已提交条数与重试次数。\n")
	return b.String()
}

// notionExportPreview 列出 Notion 实际会写入的块，并说明分块与分页规则。
func notionExportPreview(exp *sourceExport, sourceType models.SourceType, sourceID string, baseURL string) string {
	in := notionPageInput(exp, sourceType, sourceID, baseURL)
	var b strings.Builder
	fmt.Fprintf(&b, "外发预览（Notion）：《%s》\n", exp.Title)
	fmt.Fprintf(&b, "依据版本：知识卡片 v%d；转录 v%d\n", exp.CardVersion, exp.TranscriptVersion)
	b.WriteString("Notion 每次新建一页，不自动更新已有页面。\n")
	b.WriteString("将写入以下块（只列非空内容）：\n")
	fmt.Fprintf(&b, "- 原文回链：%s\n", in.SourceURL)
	if strings.TrimSpace(in.Summary) != "" {
		fmt.Fprintf(&b, "- 摘要（AI 归纳·非原文）：%s\n", firstLine(in.Summary))
	} else {
		b.WriteString("- 摘要（AI 归纳·非原文）：无\n")
	}
	notionPreviewSection(&b, "关键要点（AI 归纳·非原文）", in.KeyPoints)
	notionPreviewSection(&b, "金句（逐字原文）", in.Quotes)
	notionPreviewSection(&b, "随听片段（Snip·逐字原文）", in.Snips)
	notionPreviewSection(&b, "练习问题（问题原文；提示为 AI）", in.Questions)
	notionPreviewSection(&b, "Owner 个人笔记（按行首身份前缀区分）", in.Notes)
	b.WriteString("\n分块与分页：单条文本超过 1900 字拆成多个 rich_text；单个块最多 100 个 rich_text；创建页面时最多 100 块，其余按每批 100 块用 PATCH 追加，不截断后面的个人内容。\n")
	b.WriteString("快照失效的 Snip 只写入失效说明行（没有原文），仍在上面的 Snip 列表中。\n")
	return b.String()
}

// notionPreviewSection 按实际推送规则只列非空条目，并给出条数。
func notionPreviewSection(b *strings.Builder, heading string, items []string) {
	var valid []string
	for _, item := range items {
		if t := strings.TrimSpace(item); t != "" {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		fmt.Fprintf(b, "- %s：无\n", heading)
		return
	}
	fmt.Fprintf(b, "- %s：%d 条\n", heading, len(valid))
	for _, item := range valid {
		fmt.Fprintf(b, "    - %s\n", firstLine(item))
	}
}

// obsidianExportPreview 列出实际写入 vault 的 Markdown 章节与个人内容。
func obsidianExportPreview(exp *sourceExport, withGenerated bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "外发预览（Obsidian）：《%s》\n", exp.Title)
	fmt.Fprintf(&b, "依据版本：知识卡片 v%d；转录 v%d\n", exp.CardVersion, exp.TranscriptVersion)
	fmt.Fprintf(&b, "目标文件：%s.md（同名文件属于其它来源时另存，不覆盖）\n", sanitizeFilename(exp.Title))
	b.WriteString("\n将写入的 Markdown 章节（按顺序，只列实际存在的内容）：\n")
	b.WriteString("- frontmatter：title/source_type/source_id/generated_at/card_version/transcript_version\n")
	fmt.Fprintf(&b, "- # 标题：《%s》\n", exp.Title)
	for _, heading := range []string{"摘要", "关键要点（AI 归纳·非原文）", "章节", "金句", "提及物与概念", "标签", "随听片段（Snip）", "练习问题（自我检验）", "AI 讲解（非原文）", "Owner 笔记"} {
		if strings.Contains(exp.Markdown, "## "+heading+"\n") {
			fmt.Fprintf(&b, "- ## %s\n", heading)
		}
	}
	if strings.Contains(exp.Markdown, "## AI 讲解（非原文）") {
		b.WriteString("\nAI 讲解块：已纳入（标为 AI 讲解·非原文）。\n")
	} else if withGenerated {
		b.WriteString("\nAI 讲解块：已选择纳入，但当前没有可写入的讲解块。\n")
	} else {
		b.WriteString("\nAI 讲解块：不写入（需显式选择 with_generated=1）。\n")
	}
	b.WriteString("\n个人内容：\n")
	if len(exp.Snips) == 0 && len(exp.Notes) == 0 {
		b.WriteString("- 无\n")
	}
	for i, sn := range exp.Snips {
		fmt.Fprintf(&b, "- Snip %d（%s–%s）；证据：%s\n", i+1, clock(sn.StartSeconds), clock(sn.EndSeconds), sn.Evidence)
		if strings.TrimSpace(sn.VerbatimText) != "" {
			fmt.Fprintf(&b, "  原文：%s\n", firstLine(sn.VerbatimText))
		} else {
			b.WriteString("  原文：无（快照失效，只写入失效说明）\n")
		}
		if strings.TrimSpace(sn.Note) != "" {
			fmt.Fprintf(&b, "  个人备注（非原文）：%s\n", firstLine(sn.Note))
		}
	}
	for i, nb := range exp.Notes {
		label := "来源笔记（带引用，可核验）"
		if nb.Kind == "owner_reflection" {
			label = "我的理解（个人文本，非原文）"
		}
		fmt.Fprintf(&b, "- 笔记 %d：%s\n", i+1, label)
		if nb.AnchorVersion > 0 {
			fmt.Fprintf(&b, "  来源版本 v%d\n", nb.AnchorVersion)
		}
		fmt.Fprintf(&b, "  %s\n", firstLine(nb.Body))
	}
	fmt.Fprintf(&b, "\n练习问题：%d 条（写入“## 练习问题（自我检验）”）。\n", len(exp.Practice))
	b.WriteString("说明：Obsidian 只覆盖本来源自己的同名文件；其它来源的同名笔记不会被覆盖。\n")
	return b.String()
}

func firstLine(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}
