// Package server 实现 OrangeCast 的 HTTP 层：路由、handler、模板渲染与 REST API。
// 按职责拆分到多个文件（本文件：KnowledgeNote Markdown 下载（信息分层标注））。
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/woyin/orangecast/internal/markdown"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"github.com/woyin/orangecast/internal/store"
)

// handleDownloadMarkdown 下载单 Source 的 KnowledgeNote Markdown（Roadmap Phase 5）。
// 确定性渲染：frontmatter + 摘要/要点/章节/金句（全部带 Citation 链接）+ 标签。
// sourceExport 是一个来源导出所需的全部渲染结果，供 Markdown 下载与外部同步共用。
type sourceExport struct {
	Title             string
	Card              provider.KnowledgeCard
	Segments          []provider.Segment
	Snips             []markdown.ExcerptBlock
	Notes             []markdown.OwnerNoteBlock
	Practice          []markdown.PracticeBlock
	CardVersion       int
	TranscriptVersion int
	Markdown          string
}

// exportError 携带应返回给浏览器的状态码与文案。
type exportError struct {
	Status int
	Msg    string
}

func (e *exportError) Error() string { return e.Msg }

// buildSourceExport 读取当前知识卡片与转录，渲染 Markdown。
func (srv *Server) buildSourceExport(ctx context.Context, sourceType models.SourceType, sourceID string, withGenerated bool) (*sourceExport, *exportError) {
	card, err := srv.store.GetCurrentVersion(ctx, sourceType, sourceID, store.KindKnowledgeCard)
	if err != nil {
		return nil, &exportError{http.StatusNotFound, "尚无知识卡片"}
	}
	tr, err := srv.store.GetCurrentVersion(ctx, sourceType, sourceID, store.KindTranscript)
	if err != nil {
		return nil, &exportError{http.StatusNotFound, "尚无转录稿"}
	}
	var cardData provider.KnowledgeCard
	if err := json.Unmarshal([]byte(card.Payload), &cardData); err != nil {
		return nil, &exportError{http.StatusInternalServerError, "卡片数据损坏"}
	}
	var tp provider.TranscriptPayload
	if err := json.Unmarshal([]byte(tr.Payload), &tp); err != nil {
		return nil, &exportError{http.StatusInternalServerError, "转录数据损坏"}
	}
	title := cardData.Title
	// ADR-0018 R4：Owner 可选下沉 GeneratedDerivative 块（Paraphrase + 手选 StudyChat 回答）。
	// 默认不包含（遵守"禁止自动写入 KnowledgeNote"）；通过 ?with_generated=1 显式开启。
	// 下沉的块一律标为 AI 讲解·非原文，挂 Reference（?ref=），与 CitedDerivative（?t=）区分。
	// 确认的说话人实名映射：仅使用经 Owner 显式确认的姓名。
	if tr != nil {
		if spkMap, serr := srv.store.ListSpeakerMappings(ctx, sourceType, sourceID, tr.Version); serr == nil && len(spkMap) > 0 {
			for i := range tp.Segments {
				if confirmed := spkMap[tp.Segments[i].Speaker]; confirmed != "" {
					tp.Segments[i].Speaker = confirmed
				}
			}
		}
	}
	// K04：导出保留两类 Owner 笔记（来源笔记/个人理解）及引用、参考跳转。
	noteBlocks, _ := srv.ownerNoteBlocks(ctx, sourceType, sourceID, tp.Segments)
	// Snip 原文必须取自它自己的冻结快照：Segment ID 会在不同转录版本中复用，
	// 用当前转录解析会把历史片段指向另一段文字。
	snipBlocks := srv.excerptBlocks(ctx, sourceType, sourceID, tr.Version)
	var practiceBlocks []markdown.PracticeBlock
	if qs, qerr := srv.store.ListReviewQuestions(ctx, sourceType, sourceID); qerr == nil {
		for _, q := range qs {
			practiceBlocks = append(practiceBlocks, markdown.PracticeBlock{
				Prompt: q.Prompt, AnswerHint: q.AnswerHint, Citations: q.Citations,
			})
		}
	}
	var genBlocks []markdown.GeneratedBlock
	if withGenerated {
		// Paraphrase：Owner 明确触发的重讲，全部纳入（每锚点最近 3 条已由存储淘汰）。
		paras, _ := srv.store.ListParaphrasesForSource(ctx, sourceType, sourceID)
		for _, pr := range paras {
			genBlocks = append(genBlocks, markdown.GeneratedBlock{
				Kind: "Paraphrase", Body: pr.Body,
				References: parseSegmentIDs(pr.SegmentIDs),
			})
		}
		// StudyChat：仅纳入未被抑制的 assistant 回答（抑制的是 ReferenceCheck 失败，不应下沉）。
		sessions, _ := srv.store.ListStudySessions(ctx, sourceType, sourceID)
		for _, sess := range sessions {
			msgs, _ := srv.store.ListStudyMessages(ctx, sess.ID, false)
			for _, m := range msgs {
				if m.Role != "assistant" || m.Suppressed {
					continue
				}
				genBlocks = append(genBlocks, markdown.GeneratedBlock{
					Kind: "StudyChat", Body: m.Content,
					References: m.ReferenceSegmentIDs,
				})
			}
		}
	}
	md, err := markdown.Render(markdown.Input{
		Card: &cardData, Segments: tp.Segments,
		SourceType: string(sourceType), SourceID: sourceID,
		Title: title, BaseURL: srv.cfg.PublicURL,
		GeneratedAt:       time.Now().UTC().Format(time.RFC3339),
		GeneratedBlocks:   genBlocks,
		OwnerNoteBlocks:   noteBlocks,
		ExcerptBlocks:     snipBlocks,
		PracticeBlocks:    practiceBlocks,
		CardVersion:       card.Version,
		TranscriptVersion: tr.Version,
	})
	if err != nil {
		return nil, &exportError{http.StatusInternalServerError, "渲染失败"}
	}
	return &sourceExport{Title: title, Card: cardData, Segments: tp.Segments, Snips: snipBlocks, Notes: noteBlocks, Practice: practiceBlocks, CardVersion: card.Version, TranscriptVersion: tr.Version, Markdown: md}, nil
}

func (srv *Server) handleDownloadMarkdown(w http.ResponseWriter, r *http.Request) {
	sourceType, sourceID, rest, ok := parseSourcePath(r)
	if !ok || len(rest) < 1 || rest[0] != "download" {
		http.NotFound(w, r)
		return
	}
	exp, eerr := srv.buildSourceExport(r.Context(), sourceType, sourceID, r.URL.Query().Get("with_generated") == "1")
	if eerr != nil {
		http.Error(w, eerr.Msg, eerr.Status)
		return
	}
	filename := sanitizeFilename(exp.Title) + ".md"
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	_, _ = w.Write([]byte(exp.Markdown))
}

// ownerNoteBlocks 把两类 Owner 笔记转换为导出块（K04）。
func (srv *Server) ownerNoteBlocks(ctx context.Context, sourceType models.SourceType, sourceID string, segments []provider.Segment) ([]markdown.OwnerNoteBlock, []provider.Segment) {
	notes, err := srv.store.ListOwnerNotes(ctx, sourceType, sourceID)
	if err != nil {
		return nil, segments
	}
	blocks := make([]markdown.OwnerNoteBlock, 0, len(notes))
	for _, n := range notes {
		var citations, references []string
		_ = json.Unmarshal([]byte(n.CitationsJSON), &citations)
		_ = json.Unmarshal([]byte(n.ReferencesJSON), &references)
		var anchor models.NoteAnchor
		_ = json.Unmarshal([]byte(n.AnchorJSON), &anchor)
		anchorURL := ""
		if anchor.SnapshotID != "" {
			anchorURL = noteHref(n)
		}
		blocks = append(blocks, markdown.OwnerNoteBlock{
			AnchorURL: anchorURL, AnchorVersion: anchor.Version,
			Kind: n.Kind, Body: n.Content,
			Citations: citations, References: references, Revision: n.Revision,
		})
	}
	return blocks, segments
}

// excerptBlocks 把本来源下已保存的 Snip（learning_excerpts）转换为导出块。
// 原文来自每条 Snip 自己的 SnapshotID（冻结版本），不是当前转录；同时带上
// “当前/历史”证据身份与回跳链接，保证转录更新后旧片段仍可核对原文。
func (srv *Server) excerptBlocks(ctx context.Context, sourceType models.SourceType, sourceID string, transcriptVersion int) []markdown.ExcerptBlock {
	excerpts, err := srv.store.ListLearningExcerptsForSource(ctx, sourceType, sourceID)
	if err != nil || len(excerpts) == 0 {
		return nil
	}
	base := strings.TrimSuffix(srv.cfg.PublicURL, "/")
	blocks := make([]markdown.ExcerptBlock, 0, len(excerpts))
	for _, ex := range excerpts {
		text, evidence, evidenceURL, snapshotID := srv.excerptEvidence(ctx, ex, transcriptVersion, base)
		blocks = append(blocks, markdown.ExcerptBlock{
			StartSeconds: ex.StartSeconds,
			EndSeconds:   ex.EndSeconds,
			VerbatimText: text,
			Note:         ex.Note,
			SegmentIDs:   ex.SegmentIDs,
			Evidence:     evidence,
			EvidenceURL:  evidenceURL,
			SnapshotID:   snapshotID,
		})
	}
	return blocks
}

// excerptEvidence 按片段自己的快照读取原文与证据身份。
// 快照失效或 Segment ID 不匹配时返回明确说明，绝不回退当前转录或用空文本冒充原文。
func (srv *Server) excerptEvidence(ctx context.Context, ex models.LearningExcerpt, transcriptVersion int, base string) (string, string, string, string) {
	snap, segs, _, err := srv.store.SnapshotContent(ctx, ex.SnapshotID)
	if err != nil {
		return "", "快照已失效，无法读取原文（片段仍保留）", "", ex.SnapshotID
	}
	byID := make(map[string]string, len(segs))
	for _, sg := range segs {
		byID[sg.ID] = sg.Text
	}
	var parts []string
	for _, id := range ex.SegmentIDs {
		if t := strings.TrimSpace(byID[id]); t != "" {
			parts = append(parts, t)
		}
	}
	evidenceBase := fmt.Sprintf("转录快照 v%d", snap.ContentVersion)
	if snap.ContentVersion == transcriptVersion {
		evidenceBase += "（当前）"
	} else {
		evidenceBase += fmt.Sprintf("（历史；当前转录 v%d）", transcriptVersion)
	}
	evidenceURL := fmt.Sprintf("%s/evidence/%s?t=%s", base, url.PathEscape(snap.ID), strconv.FormatFloat(ex.StartSeconds, 'f', 1, 64))
	text := strings.Join(parts, " ")
	if strings.TrimSpace(text) == "" {
		return "", evidenceBase + "：快照中找不到该片段的原文（Segment ID 不匹配）", evidenceURL, snap.ID
	}
	return text, evidenceBase, evidenceURL, snap.ID
}
