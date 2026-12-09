package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
	"strings"
	"time"
	"unicode"
)

// KnowledgeSearchQuery bounds local-only retrieval and preserves explicit filters.
type KnowledgeSearchQuery struct {
	Question                                                        *provider.FrozenLearningQuestion
	Recall                                                          bool
	SendProvider, RecallProfileID                                   string // internal eligible recall; ordinary local search remains unrestricted
	MetadataOnly                                                    bool   // bounded snippet, no full body transfer; internal recall may request 200 hits
	Text, Kind, SourceType, SourceID, PodcastID, Theme, From, Until string
	Page, PerPage                                                   int
	IncludeDrafts, IncludeHistory                                   bool
}

// KnowledgeSearchHit keeps an identity, ranking reason and source/paragraph position.
type KnowledgeSearchHit struct {
	LexicalProtected                                                                                                bool
	MatchKind                                                                                                       string
	Key, Kind, ObjectID, SourceType, SourceID, Title, Snippet, SegmentID, SnapshotID, Visibility, CreatedAt, Reason string
	Revision                                                                                                        int
	Position, Rank                                                                                                  float64
}

// KnowledgeSearchResult is a bounded page with an exact filtered count.
type KnowledgeSearchResult struct {
	Hits                 []KnowledgeSearchHit
	Total, Page, PerPage int
}

// The local adapter provides lexical aliases, not general semantic understanding.
var knowledgeAliases = map[string][]string{
	"retrieval practice": {"主动回忆", "回忆练习"}, "主动回忆": {"retrieval practice", "回忆练习"},
	"spaced repetition": {"间隔重复", "间隔学习"}, "间隔学习": {"spaced repetition", "间隔重复"},
	"working memory": {"工作记忆"}, "工作记忆": {"working memory"},
	"source attribution": {"来源归因"}, "来源归因": {"source attribution"},
}

func knowledgeMatchQuery(text string) string {
	var groups []string
	variants := []string{strings.ToLower(strings.TrimSpace(text))}
	if aliases := knowledgeAliases[variants[0]]; len(aliases) > 0 {
		variants = append(variants, aliases...)
	}
	for _, variant := range variants {
		words := strings.FieldsFunc(variant, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
		var terms []string
		for _, word := range words {
			rs := []rune(word)
			hasHan := false
			for i, r := range rs {
				if unicode.Is(unicode.Han, r) {
					hasHan = true
					if i+1 < len(rs) && unicode.Is(unicode.Han, rs[i+1]) {
						terms = append(terms, "h"+hex.EncodeToString([]byte(string(rs[i:i+2]))))
					} else if len(rs) == 1 {
						terms = append(terms, "h"+hex.EncodeToString([]byte(string(r))))
					}
				}
			}
			if !hasHan {
				terms = append(terms, `"`+strings.ReplaceAll(word, `"`, `""`)+`"`)
			}
		}
		if len(terms) > 0 {
			groups = append(groups, "("+strings.Join(terms, " AND ")+")")
		}
	}
	return strings.Join(groups, " OR ")
}

// SearchKnowledge retrieves indexed content without scanning vectors or calling a model.
type knowledgeSearchPlan struct {
	Query      KnowledgeSearchQuery
	From, Rank string
	Args       []any
	Empty      bool
}

// knowledgePlan centralizes source, version and Owner scope predicates for FTS
// and vector candidates. Building a plan never queues or calls a provider.
func (s *Store) knowledgePlan(ctx context.Context, q KnowledgeSearchQuery) (knowledgeSearchPlan, error) {
	if err := validateKnowledgeSearchFilters(q); err != nil {
		return knowledgeSearchPlan{}, err
	}
	if err := normalizeKnowledgeSearchPage(&q); err != nil {
		return knowledgeSearchPlan{}, err
	}
	lexicalText := knowledgeNaturalQuery(q.Text)
	match := knowledgeMatchQuery(lexicalText)
	if q.Recall {
		match = knowledgeRecallQuery(q.Text)
	}
	if strings.TrimSpace(q.Text) != "" && match == "" {
		return knowledgeSearchPlan{Query: q, Empty: true}, nil
	}
	const ftsJoin = " JOIN knowledge_search_fts f ON f.rowid=d.rowid"
	const ftsRank = "bm25(knowledge_search_fts,3.0,5.0,1.0)"
	join := ""
	rank := "0.0"
	filters := knowledgeSearchFilters{where: []string{"1=1"}}
	if clause, extra := questionMaterialFilter(q.Question); clause != "" {
		filters.where = append(filters.where, clause)
		filters.args = append(filters.args, extra...)
	}
	if match != "" {
		join = ftsJoin
		rank = ftsRank
		filters.addTextMatch(match, lexicalText, q.Recall)
	}
	filters.addKindAndSource(q)
	if q.Theme != "" {
		themeMatch := knowledgeMatchQuery(q.Theme)
		if themeMatch == "" {
			return knowledgeSearchPlan{Query: q, Empty: true}, nil
		}
		join = ftsJoin
		rank = ftsRank
		filters.where = append(filters.where, "knowledge_search_fts MATCH ?")
		filters.args = append(filters.args, themeMatch)
	}
	filters.addVisibility(q)
	filters.addRecallPolicy(q)
	if q.Kind == "keypoint" {
		join += " JOIN keypoint_index live_k ON live_k.id=d.object_id"
	}
	if q.Kind == "" || q.Kind == "original" {
		if err := s.checkKnowledgeSearchIndex(ctx, q.SourceID); err != nil {
			return knowledgeSearchPlan{}, err
		}
	}
	from := " FROM knowledge_search_docs d" + join + " WHERE " + strings.Join(filters.where, " AND ")
	return knowledgeSearchPlan{Query: q, From: from, Rank: rank, Args: filters.args}, nil
}

func validateKnowledgeSearchFilters(q KnowledgeSearchQuery) error {
	if len([]rune(q.Text)) > 200 || len(q.Theme) > 200 || len(q.SourceID) > 200 || len(q.PodcastID) > 200 {
		return ErrInvalidEditorialState
	}
	if q.SourceType != "" && !validSourceType(models.SourceType(q.SourceType)) {
		return ErrInvalidEditorialState
	}
	for _, value := range []string{q.From, q.Until} {
		if value != "" {
			if _, err := time.Parse("2006-01-02", value); err != nil {
				return ErrInvalidEditorialState
			}
		}
	}
	if q.From != "" && q.Until != "" && q.From > q.Until {
		return ErrInvalidEditorialState
	}
	allowed := map[string]bool{"": true, "original": true, "document": true, "keypoint": true, "source_note": true, "owner_reflection": true, "article": true, "notes": true, "materials": true, "understanding": true}
	if !allowed[q.Kind] {
		return ErrInvalidEditorialState
	}
	return nil
}

func normalizeKnowledgeSearchPage(q *KnowledgeSearchQuery) error {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Page > 10000 {
		return ErrInvalidEditorialState
	}
	maxPage := 100
	if q.Recall && q.MetadataOnly {
		maxPage = 200
	}
	if q.PerPage < 1 || q.PerPage > maxPage {
		q.PerPage = 20
	}
	return nil
}

type knowledgeSearchFilters struct {
	where []string
	args  []any
}

func (filters *knowledgeSearchFilters) addTextMatch(match, lexicalText string, recall bool) {
	filters.where = append(filters.where, "knowledge_search_fts MATCH ?")
	filters.args = append(filters.args, match)
	clause, extra := knowledgePhraseFilter(lexicalText)
	if clause != "" && !recall {
		filters.where = append(filters.where, clause)
		filters.args = append(filters.args, extra...)
	}
}

func (filters *knowledgeSearchFilters) addKindAndSource(q KnowledgeSearchQuery) {
	if q.Kind == "materials" {
		filters.where = append(filters.where, "d.kind IN ('keypoint','source_note','owner_reflection','understanding')")
	} else if q.Kind == "notes" {
		filters.where = append(filters.where, "d.kind IN ('source_note','owner_reflection')")
	} else if q.Kind != "" {
		filters.where = append(filters.where, "d.kind=?")
		filters.args = append(filters.args, q.Kind)
	}
	for _, filter := range []struct{ field, value string }{{"source_type", q.SourceType}, {"source_id", q.SourceID}} {
		if filter.value != "" {
			filters.where = append(filters.where, "(d."+filter.field+"=? OR (d.kind='article' AND EXISTS(SELECT 1 FROM knowledge_article_material_refs m WHERE m.article_id=d.object_id AND m.revision=d.revision AND m."+filter.field+"=?)) OR (d.kind='understanding' AND EXISTS(SELECT 1 FROM understanding_references ur WHERE ur.snapshot_id=d.object_id AND ur.purged=0 AND (ur."+filter.field+"=? OR (ur.kind='article' AND EXISTS(SELECT 1 FROM knowledge_article_material_refs um WHERE um.article_id=ur.object_id AND um.revision=ur.version AND um."+filter.field+"=?))))))")
			filters.args = append(filters.args, filter.value, filter.value, filter.value, filter.value)
		}
	}
	if q.PodcastID != "" {
		filters.where = append(filters.where, "EXISTS(SELECT 1 FROM episodes ep WHERE ep.podcast_id=? AND ((d.source_type='episode' AND ep.id=d.source_id) OR (d.kind='article' AND EXISTS(SELECT 1 FROM knowledge_article_material_refs m WHERE m.article_id=d.object_id AND m.revision=d.revision AND m.source_type='episode' AND m.source_id=ep.id))))")
		filters.args = append(filters.args, q.PodcastID)
	}
}

func (filters *knowledgeSearchFilters) addVisibility(q KnowledgeSearchQuery) {
	if q.From != "" {
		filters.where = append(filters.where, "d.created_at>=?")
		filters.args = append(filters.args, q.From)
	}
	if q.Until != "" {
		filters.where = append(filters.where, "d.created_at<=?")
		filters.args = append(filters.args, q.Until+" 23:59:59")
	}
	visibility := []string{"'current'"}
	if q.IncludeDrafts {
		visibility = append(visibility, "'draft'")
	}
	if q.IncludeHistory {
		visibility = append(visibility, "'history'", "'invalid'")
	}
	filters.where = append(filters.where, "d.visibility IN ("+strings.Join(visibility, ",")+")")
	// Archive filtering is local; external-send policy is checked only at the paid seam.
	filters.where = append(filters.where, `(d.source_id='' OR (d.source_type='episode' AND EXISTS(SELECT 1 FROM episodes e WHERE e.id=d.source_id AND e.archived_at IS NULL)) OR (d.source_type='upload' AND EXISTS(SELECT 1 FROM uploads u WHERE u.id=d.source_id AND u.archived_at IS NULL)) OR (d.source_type='document' AND EXISTS(SELECT 1 FROM documents x WHERE x.id=d.source_id AND x.archived_at IS NULL)))`)
}

func (filters *knowledgeSearchFilters) addRecallPolicy(q KnowledgeSearchQuery) {
	if !q.Recall || q.SendProvider == "" {
		return
	}
	var policies []string
	for _, source := range []struct{ kind, table string }{{"episode", "episodes"}, {"upload", "uploads"}, {"document", "documents"}} {
		policies = append(policies, "(d.source_type='"+source.kind+"' AND EXISTS(SELECT 1 FROM "+source.table+" p WHERE p.id=d.source_id AND (p.model_data_policy='external_allowed' OR (p.model_data_policy='approved_providers_only' AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(p.approved_providers_json) THEN p.approved_providers_json ELSE '[]' END) a WHERE lower(trim(a.value))=lower(trim(?)))))))")
		filters.args = append(filters.args, q.SendProvider)
	}
	filters.where = append(filters.where, "("+strings.Join(policies, " OR ")+" OR "+understandingSendSQL("d", ":understanding_provider", false)+")")
	filters.args = append(filters.args, sql.Named("understanding_provider", q.SendProvider))
	filters.where = append(filters.where, "(d.kind!='keypoint' OR EXISTS(SELECT 1 FROM keypoint_index k WHERE k.id=d.object_id AND k.stale_at IS NULL AND k.evidence_status!='stale' AND k.production_status!='dismissed' AND k.quality_status IN ('ready','owner_confirmed')))")
	if q.RecallProfileID != "" {
		filters.where = append(filters.where, "(d.kind!='keypoint' OR NOT EXISTS(SELECT 1 FROM editorial_relevance er WHERE er.keypoint_id=d.object_id AND er.editorial_profile_id=? AND (er.owner_override='excluded' OR er.assessment='irrelevant')))")
		filters.args = append(filters.args, q.RecallProfileID)
	}
}

func (s *Store) checkKnowledgeSearchIndex(ctx context.Context, sourceID string) error {
	var failures int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_search_docs WHERE kind='index_error' AND (?='' OR source_id=?)`, sourceID, sourceID).Scan(&failures); err != nil {
		return err
	}
	if failures > 0 {
		return fmt.Errorf("来源转录损坏，全文索引不完整，请处理来源后重建")
	}
	return nil
}

// SearchKnowledge 通过统一检索入口读取本地知识结果。
func (s *Store) SearchKnowledge(ctx context.Context, q KnowledgeSearchQuery) (KnowledgeSearchResult, error) {
	return s.searchKnowledgeKeys(ctx, q, nil)
}

func (s *Store) searchKnowledgeKeys(ctx context.Context, q KnowledgeSearchQuery, keys []string) (KnowledgeSearchResult, error) {
	plan, err := s.knowledgePlan(ctx, q)
	if err != nil {
		return KnowledgeSearchResult{}, err
	}
	q = plan.Query
	result := KnowledgeSearchResult{Page: q.Page, PerPage: q.PerPage}
	if plan.Empty {
		return result, nil
	}
	if q.Recall && q.MetadataOnly && keys == nil && plan.Rank != "0.0" {
		return s.searchKnowledgeRankedPage(ctx, plan)
	}
	from, rank, args := plan.From, plan.Rank, plan.Args
	if keys != nil {
		if len(keys) == 0 {
			return result, nil
		}
		if len(keys) > 400 {
			return result, ErrInvalidEditorialState
		}
		marks := make([]string, len(keys))
		for i, key := range keys {
			marks[i] = "?"
			args = append(args, key)
		}
		from += " AND d.key IN (" + strings.Join(marks, ",") + ")"
	}
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*)"+from, args...).Scan(&result.Total); err != nil {
		return result, fmt.Errorf("知识索引检索失败: %w", err)
	}
	bodyColumn := "d.body"
	if q.MetadataOnly {
		bodyColumn = "substr(d.body,1,280)"
	}
	query := "SELECT d.key,d.kind,d.object_id,d.revision,d.source_type,d.source_id,d.title," + bodyColumn + ",d.position,d.segment_id,d.snapshot_id,d.visibility,d.created_at," + rank + from + " ORDER BY " + rank + ",d.updated_at DESC,d.key LIMIT ? OFFSET ?"
	paged := append(append([]any(nil), args...), q.PerPage, (q.Page-1)*q.PerPage)
	rows, err := s.DB.QueryContext(ctx, query, paged...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		hit, err := scanKnowledgeSearchHit(rows, q)
		if err != nil {
			return result, err
		}
		result.Hits = append(result.Hits, hit)
	}
	return result, rows.Err()
}

func scanKnowledgeSearchHit(rows *sql.Rows, q KnowledgeSearchQuery, extra ...any) (KnowledgeSearchHit, error) {
	var hit KnowledgeSearchHit
	var body string
	targets := []any{&hit.Key, &hit.Kind, &hit.ObjectID, &hit.Revision, &hit.SourceType, &hit.SourceID, &hit.Title, &body, &hit.Position, &hit.SegmentID, &hit.SnapshotID, &hit.Visibility, &hit.CreatedAt, &hit.Rank}
	targets = append(targets, extra...)
	if err := rows.Scan(targets...); err != nil {
		return KnowledgeSearchHit{}, err
	}
	hit.Snippet = knowledgeSnippet(body, q.Text, 280)
	hit.MatchKind = "lexical"
	hit.Reason = "本地全文/中文双字词匹配"
	if q.Recall {
		hit.Reason = "本地宽召回：词项重合"
	}
	if strings.TrimSpace(q.Text) == "" && q.Theme == "" {
		hit.Reason = "按更新时间列出"
	}
	return hit, nil
}

func (s *Store) searchKnowledgeLexicalPool(ctx context.Context, q KnowledgeSearchQuery) (KnowledgeSearchResult, error) {
	q.Page, q.PerPage, q.MetadataOnly = 1, 100, true
	plan, err := s.knowledgePlan(ctx, q)
	if err != nil {
		return KnowledgeSearchResult{}, err
	}
	return s.searchKnowledgeRankedPage(ctx, plan)
}

// searchKnowledgeRankedPage shares the eligible match scan between counting and
// ranking. It projects snippets only for the requested page.
func (s *Store) searchKnowledgeRankedPage(ctx context.Context, plan knowledgeSearchPlan) (KnowledgeSearchResult, error) {
	q := plan.Query
	result := KnowledgeSearchResult{Page: q.Page, PerPage: q.PerPage}
	if plan.Empty {
		return result, nil
	}
	query := `WITH matched AS MATERIALIZED (SELECT d.rowid AS doc_rowid,d.key,d.updated_at,` + plan.Rank + ` AS score` + plan.From + `),
	selected AS MATERIALIZED (SELECT * FROM matched ORDER BY score,updated_at DESC,key LIMIT ? OFFSET ?)
	SELECT d.key,d.kind,d.object_id,d.revision,d.source_type,d.source_id,d.title,substr(d.body,1,280),d.position,d.segment_id,d.snapshot_id,d.visibility,d.created_at,selected.score,(SELECT COUNT(*) FROM matched)
	FROM selected JOIN knowledge_search_docs d ON d.rowid=selected.doc_rowid ORDER BY selected.score,selected.updated_at DESC,selected.key`
	args := append(append([]any(nil), plan.Args...), q.PerPage, (q.Page-1)*q.PerPage)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		hit, err := scanKnowledgeSearchHit(rows, q, &result.Total)
		if err != nil {
			return result, err
		}
		result.Hits = append(result.Hits, hit)
	}
	if err := rows.Close(); err != nil {
		return result, err
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	if len(result.Hits) == 0 && q.Page > 1 {
		// An out-of-range page has no row to carry the total.
		if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*)"+plan.From, plan.Args...).Scan(&result.Total); err != nil {
			return result, fmt.Errorf("知识索引检索失败: %w", err)
		}
	}
	return result, nil
}

func knowledgeSnippet(body, query string, limit int) string {
	rs := []rune(body)
	if len(rs) <= limit {
		return body
	}
	start := 0
	if idx := strings.Index(strings.ToLower(body), strings.ToLower(strings.TrimSpace(query))); idx > 0 {
		start = len([]rune(body[:idx])) - 40
		if start < 0 {
			start = 0
		}
	}
	end := start + limit
	if end > len(rs) {
		end = len(rs)
	}
	snippet := string(rs[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(rs) {
		snippet += "…"
	}
	return snippet
}

// RebuildKnowledgeSearch rebuilds derived projections transactionally, without remote calls.
func (s *Store) RebuildKnowledgeSearch(ctx context.Context) error {
	// The data selectors are the same ones used for migration backfill; trigger
	// definitions remain unchanged. Replaying only INSERT SELECT statements avoids
	// constructing a second, divergent projection in Go.
	migration, err := migrationsFS.ReadFile("migrations/0060_knowledge_search.sql")
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM knowledge_search_docs`); err != nil {
		return err
	}
	for _, line := range strings.Split(string(migration), "\n") {
		if strings.HasPrefix(line, "INSERT INTO knowledge_search_docs(") {
			if _, err := tx.ExecContext(ctx, line); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO knowledge_search_docs(key,kind,object_id,revision,title,body,tokens,visibility,created_at,updated_at) SELECT 'understanding:'||u.id,'understanding',u.id,u.version,q.body||' · 我的理解',u.answer||char(10)||u.uncertainty||char(10)||u.next_step,cwp_search_tokens(u.answer||' '||u.uncertainty||' '||u.next_step),CASE WHEN h.current_snapshot_id=u.id THEN 'current' ELSE 'history' END,u.created_at,u.created_at FROM understanding_snapshots u JOIN understanding_heads h ON h.question_id=u.question_id JOIN learning_questions q ON q.id=u.question_id`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO knowledge_search_fts(knowledge_search_fts) VALUES('integrity-check')`); err != nil {
		return err
	}
	return tx.Commit()
}

func knowledgePhraseFilter(text string) (string, []any) {
	text = strings.ToLower(strings.TrimSpace(text))
	variants := append([]string{text}, knowledgeAliases[text]...)
	var groups []string
	var args []any
	for _, variant := range variants {
		words := strings.FieldsFunc(variant, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
		var terms []string
		for _, word := range words {
			terms = append(terms, "instr(lower(d.title||' '||d.question||' '||d.body),?)>0")
			args = append(args, word)
		}
		if len(terms) > 0 {
			groups = append(groups, "("+strings.Join(terms, " AND ")+")")
		}
	}
	if len(groups) == 0 {
		return "", nil
	}
	return "(" + strings.Join(groups, " OR ") + ")", args
}

// KnowledgeSearchSource is a bounded source selector with human-readable labels.
type KnowledgeSearchSource struct{ SourceType, SourceID, Title string }

// ListKnowledgeSearchSources returns metadata only, never entire library bodies.
func (s *Store) ListKnowledgeSearchSources(ctx context.Context) ([]KnowledgeSearchSource, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT d.source_type,d.source_id,COALESCE(e.title,u.original_filename,doc.title,MAX(d.title)) FROM knowledge_search_docs d LEFT JOIN episodes e ON d.source_type='episode' AND e.id=d.source_id LEFT JOIN uploads u ON d.source_type='upload' AND u.id=d.source_id LEFT JOIN documents doc ON d.source_type='document' AND doc.id=d.source_id WHERE d.source_id!='' GROUP BY d.source_type,d.source_id ORDER BY MAX(d.updated_at) DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KnowledgeSearchSource
	for rows.Next() {
		var source KnowledgeSearchSource
		if err := rows.Scan(&source.SourceType, &source.SourceID, &source.Title); err != nil {
			return nil, err
		}
		out = append(out, source)
	}
	return out, rows.Err()
}

func knowledgeRecallQuery(text string) string {
	var terms []string
	for _, token := range strings.Fields(knowledgeTokens(text)) {
		if strings.HasPrefix(token, "h") && len(token) == 7 {
			continue
		}
		terms = append(terms, `"`+strings.ReplaceAll(token, `"`, `""`)+`"`)
	}
	return strings.Join(terms, " OR ")
}

// knowledgeNaturalQuery removes only boundary question phrases. Interior words,
// aliases and all source/version filters retain their original meaning.
func knowledgeNaturalQuery(text string) string {
	original := strings.TrimSpace(text)
	core := strings.TrimRight(original, "？?！!。")
	for _, head := range []string{"请问", "为什么要", "如何使用", "怎样使用", "如何", "怎么", "怎样"} {
		core = strings.TrimPrefix(core, head)
	}
	for _, tail := range []string{"有什么作用", "有什么用", "是什么意思", "是什么", "怎么做", "吗", "呢"} {
		core = strings.TrimSuffix(core, tail)
	}
	core = strings.TrimSpace(core)
	if len([]rune(core)) < 2 {
		return original
	}
	return core
}
