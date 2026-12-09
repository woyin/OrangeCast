package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

// KnowledgeEmbeddingCapacity 限制索引窗口总量。
const KnowledgeEmbeddingCapacity = 50000

// EmbeddingSource Source choices are Owner-confirmed, not inferred from a successful model call.
type EmbeddingSource struct {
	SourceType string `json:"source_type"`
	SourceID   string `json:"source_id"`
}

// KnowledgeEmbeddingConfig 保存独立 embedding 的启用、范围和安全身份。
type KnowledgeEmbeddingConfig struct {
	provider.EmbeddingConfig
	Enabled         bool `json:"enabled"`
	Revision        int  `json:"revision"`
	SemanticEnabled bool `json:"semantic_enabled"`
	WindowCapacity  int  `json:"window_capacity"`
}

// EmbeddingWindow 绑定完整输入、来源、版本及向量索引身份。
type EmbeddingWindow struct {
	DocKey        string            `json:"doc_key"`
	WindowNo      int               `json:"window_no"`
	Revision      int               `json:"revision"`
	ContentHash   string            `json:"content_hash"`
	Input         string            `json:"input"`
	ScopeRevision int               `json:"scope_revision"`
	Sources       []EmbeddingSource `json:"sources"`
}

// EmbeddingIndexStatus 投影当前索引规模、待处理事件及配置。
type EmbeddingIndexStatus struct {
	Config                                         *KnowledgeEmbeddingConfig
	Sources                                        []EmbeddingSource
	IndexedWindows, PendingObjects, SkippedObjects int
	DeleteEpoch                                    int64
	CapacityBlocked                                bool
}

// RegisterKnowledgeEmbeddingConfig is called after an explicit successful
// preflight. The registered dimension is immutable, and indexing stays disabled.
func (s *Store) RegisterKnowledgeEmbeddingConfig(ctx context.Context, cfg provider.EmbeddingConfig) error {
	for _, id := range []string{cfg.ID, cfg.ConnectionID} {
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 32 {
			return ErrInvalidEditorialState
		}
	}
	measured, e := cfg.WithDimensions(cfg.Dimensions)
	if e != nil || (cfg.Profile != "" && (cfg.Profile != "jina-retrieval-v1" || !strings.HasPrefix(cfg.Model, "jina-embeddings-v5-text-"))) {
		return ErrInvalidEditorialState
	}
	expected := measured.ID
	if cfg.ID != expected || cfg.Provider != "embedding-"+cfg.ConnectionID[:16] || cfg.Dimensions < 1 || cfg.Dimensions > provider.EmbeddingMaxDimensions || cfg.Unit != "input_tokens" || strings.TrimSpace(cfg.Model) == "" || len(cfg.Model) > 200 {
		return ErrInvalidEditorialState
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO knowledge_embedding_configs(id,connection_id,provider,model,dimensions,unit,profile)VALUES(?,?,?,?,?,?,?) ON CONFLICT(id)DO NOTHING`, cfg.ID, cfg.ConnectionID, cfg.Provider, cfg.Model, cfg.Dimensions, cfg.Unit, cfg.Profile)
	return err
}

// GetKnowledgeEmbeddingConfig 读取已保存配置，不触发预检或供应商调用。
func (s *Store) GetKnowledgeEmbeddingConfig(ctx context.Context, id string) (*KnowledgeEmbeddingConfig, error) {
	c := &KnowledgeEmbeddingConfig{}
	err := s.DB.QueryRowContext(ctx, `SELECT id,connection_id,provider,model,dimensions,unit,enabled,revision,semantic_enabled,window_capacity,profile FROM knowledge_embedding_configs WHERE id=?`, id).Scan(&c.ID, &c.ConnectionID, &c.Provider, &c.Model, &c.Dimensions, &c.Unit, &c.Enabled, &c.Revision, &c.SemanticEnabled, &c.WindowCapacity, &c.Profile)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// ChangeKnowledgeEmbeddingScope requires a measured config and explicit choices.
// Every change clears its vectors and advances the cache epoch in the same tx.
func (s *Store) ChangeKnowledgeEmbeddingScope(ctx context.Context, id string, expected int, enabled bool, sources []EmbeddingSource) (*KnowledgeEmbeddingConfig, error) {
	if expected < 1 || len(sources) > 1000 {
		return nil, ErrInvalidEditorialState
	}
	seen := map[EmbeddingSource]bool{}
	for _, source := range sources {
		if !validSourceType(models.SourceType(source.SourceType)) || source.SourceID == "" || len(source.SourceID) > 200 || seen[source] {
			return nil, ErrInvalidEditorialState
		}
		seen[source] = true
	}
	cfg, err := s.GetKnowledgeEmbeddingConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE knowledge_embedding_configs SET enabled=?,semantic_enabled=0,revision=revision+1,updated_at=datetime('now') WHERE id=? AND revision=?`, enabled, id, expected)
	if err != nil {
		return nil, err
	}
	count, _ := result.RowsAffected()
	if count != 1 {
		return nil, ErrConflict
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM knowledge_embedding_sources WHERE config_id=?`, id); err != nil {
		return nil, err
	}
	for _, source := range sources {
		var exists int
		if err = tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE id=? AND archived_at IS NULL`, sourceTable(models.SourceType(source.SourceType))), source.SourceID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists != 1 {
			return nil, ErrNotFound
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO knowledge_embedding_sources(config_id,source_type,source_id)VALUES(?,?,?)`, id, source.SourceType, source.SourceID); err != nil {
			return nil, err
		}
	}
	for _, query := range []string{`DELETE FROM knowledge_embedding_vectors WHERE config_id=?`, `DELETE FROM knowledge_embedding_events WHERE config_id=?`, `INSERT INTO knowledge_embedding_events(config_id,doc_key,action) SELECT ?,key,'upsert' FROM knowledge_search_docs WHERE visibility='current'`, `UPDATE knowledge_embedding_state SET delete_epoch=delete_epoch+1,index_epoch=index_epoch+1 WHERE id=1`} {
		if strings.Contains(query, "?") {
			_, err = tx.ExecContext(ctx, query, id)
		} else {
			_, err = tx.ExecContext(ctx, query)
		}
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	cfg.Enabled = enabled
	cfg.SemanticEnabled = false
	cfg.Revision = expected + 1
	return cfg, nil
}

// Qualified SQL is shared by prepare/adopt/cache reads, so a cached vector cannot
// outlive a Source policy or a passed-article's complete source provenance.
func embeddingSourceQualified(alias string) string {
	var alternatives []string
	for _, source := range []struct{ kind, table string }{{"episode", "episodes"}, {"upload", "uploads"}, {"document", "documents"}} {
		alternatives = append(alternatives, `(`+alias+`.source_type='`+source.kind+`' AND EXISTS(SELECT 1 FROM `+source.table+` es JOIN knowledge_embedding_sources chosen ON chosen.config_id=:config AND chosen.source_type='`+source.kind+`' AND chosen.source_id=es.id WHERE es.id=`+alias+`.source_id AND es.archived_at IS NULL AND NOT EXISTS(SELECT 1 FROM source_snapshots purged WHERE purged.source_type='`+source.kind+`' AND purged.source_id=es.id AND purged.status='purged') AND (es.model_data_policy='external_allowed' OR (es.model_data_policy='approved_providers_only' AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(es.approved_providers_json) THEN es.approved_providers_json ELSE '[]' END) ap WHERE lower(trim(ap.value))=lower(trim(:provider)))))))`)
	}
	return "(" + strings.Join(alternatives, " OR ") + ")"
}
func embeddingDocumentQualified() string {
	return `d.visibility='current' AND d.kind IN ('original','document','keypoint','source_note','owner_reflection','article','understanding') AND (d.kind!='keypoint' OR EXISTS(SELECT 1 FROM keypoint_index k WHERE k.id=d.object_id AND k.stale_at IS NULL AND k.evidence_status!='stale' AND k.production_status!='dismissed' AND k.quality_status IN ('ready','owner_confirmed'))) AND (` + embeddingSourceQualified("d") + ` OR ` + understandingSendSQL("d", ":provider", true) + ` OR (d.kind='article' AND EXISTS(SELECT 1 FROM knowledge_article_material_refs m WHERE m.article_id=d.object_id AND m.revision=d.revision) AND NOT EXISTS(SELECT 1 FROM knowledge_article_material_refs m WHERE m.article_id=d.object_id AND m.revision=d.revision AND NOT ` + embeddingSourceQualified("m") + `)))`
}
func embeddingSQLArgs(cfg *KnowledgeEmbeddingConfig) []any {
	return []any{sql.Named("config", cfg.ID), sql.Named("provider", cfg.Provider)}
}

func embeddingWindows(key string, revision int, title, body string, scopeRevision int) ([]EmbeddingWindow, error) {
	// Never slice an Owner expression or a source paragraph to fit a model cap.
	// All chunks retain the underlying stable document/segment identity.
	return embeddingWindowsProfile(key, revision, title, body, scopeRevision, "")
}

func embeddingWindowsProfile(key string, revision int, title, body string, scopeRevision int, profile string) ([]EmbeddingWindow, error) {
	target := provider.EmbeddingMaxInputBytes
	if profile == "jina-retrieval-v1" {
		target = 1536
	}
	prefix := strings.TrimSpace(title) + "\n\n"
	if len(prefix) >= provider.EmbeddingMaxInputBytes {
		return nil, ErrInvalidEditorialState
	}
	var chunks []string
	current := ""
	for _, paragraph := range strings.Split(body, "\n\n") {
		if strings.TrimSpace(paragraph) == "" {
			continue
		}
		if len(prefix)+len(paragraph) > provider.EmbeddingMaxInputBytes {
			return nil, ErrInvalidEditorialState
		}
		if current != "" && len(prefix)+len(current)+2+len(paragraph) > target {
			chunks = append(chunks, prefix+current)
			parts := strings.Split(current, "\n\n")
			last := parts[len(parts)-1]
			current = ""
			if profile != "" && len(last) <= 512 && len(prefix)+len(last)+2+len(paragraph) <= target {
				current = last
			}
		}
		if current != "" {
			current += "\n\n"
		}
		current += paragraph
	}
	if current != "" {
		chunks = append(chunks, prefix+current)
	}
	if len(chunks) == 0 {
		return nil, ErrInvalidEditorialState
	}
	out := make([]EmbeddingWindow, len(chunks))
	for i, input := range chunks {
		hash := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d\x00%s", key, revision, i, input)))
		out[i] = EmbeddingWindow{DocKey: key, WindowNo: i, Revision: revision, ContentHash: fmt.Sprintf("%x", hash), Input: input, ScopeRevision: scopeRevision}
	}
	return out, nil
}

type embeddingDocument struct {
	key, title, body, kind, objectID, sourceType, sourceID string
	revision                                               int
}

func (s *Store) embeddingWindowSources(ctx context.Context, doc embeddingDocument) ([]EmbeddingSource, error) {
	if doc.kind == "understanding" {
		rows, err := s.DB.QueryContext(ctx, understandingSourceRowsSQL(), doc.objectID, doc.objectID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []EmbeddingSource{}
		for rows.Next() {
			var v EmbeddingSource
			if err = rows.Scan(&v.SourceType, &v.SourceID); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
	if doc.kind != "article" {
		return []EmbeddingSource{{doc.sourceType, doc.sourceID}}, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT source_type,source_id FROM knowledge_article_material_refs WHERE article_id=? AND revision=? ORDER BY source_type,source_id`, doc.objectID, doc.revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EmbeddingSource
	for rows.Next() {
		var v EmbeddingSource
		if err = rows.Scan(&v.SourceType, &v.SourceID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PrepareKnowledgeEmbeddingBatch returns at most 16 complete windows. It neither
// enqueues jobs nor calls a model, even if there are incremental events.
func (s *Store) PrepareKnowledgeEmbeddingBatch(ctx context.Context, id string) ([]EmbeddingWindow, error) {
	cfg, err := s.GetKnowledgeEmbeddingConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, ErrInvalidEditorialState
	}
	var count int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_embedding_vectors WHERE config_id=?`, id).Scan(&count); err != nil {
		return nil, err
	}
	if count >= cfg.WindowCapacity {
		return nil, fmt.Errorf("%w: embedding capacity reached", ErrInvalidEditorialState)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT d.key,d.revision,d.title,d.body,d.kind,d.object_id,d.source_type,d.source_id FROM knowledge_embedding_events ev JOIN knowledge_search_docs d ON d.key=ev.doc_key WHERE ev.config_id=:config AND ev.action='upsert' AND ev.reason!='window_too_large' AND length(CAST(d.body AS BLOB))<=1048576 AND `+embeddingDocumentQualified()+` ORDER BY ev.created_at,ev.doc_key LIMIT 16`, embeddingSQLArgs(cfg)...)
	if err != nil {
		return nil, err
	}
	var docs []embeddingDocument
	for rows.Next() {
		var d embeddingDocument
		if err = rows.Scan(&d.key, &d.revision, &d.title, &d.body, &d.kind, &d.objectID, &d.sourceType, &d.sourceID); err != nil {
			rows.Close()
			return nil, err
		}
		docs = append(docs, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var out []EmbeddingWindow
	for _, doc := range docs {
		windows, err := embeddingWindowsProfile(doc.key, doc.revision, doc.title, doc.body, cfg.Revision, cfg.Profile)
		if err != nil {
			if _, err = s.DB.ExecContext(ctx, `UPDATE knowledge_embedding_events SET reason='window_too_large' WHERE config_id=? AND doc_key=?`, id, doc.key); err != nil {
				return nil, err
			}
			continue
		}
		refs, err := s.embeddingWindowSources(ctx, doc)
		if err != nil {
			return nil, err
		}
		for _, window := range windows {
			var exists int
			if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_embedding_vectors WHERE config_id=? AND doc_key=? AND window_no=? AND revision=? AND content_hash=? AND dimensions=?`, id, doc.key, window.WindowNo, window.Revision, window.ContentHash, cfg.Dimensions).Scan(&exists); err != nil {
				return nil, err
			}
			if exists == 1 {
				continue
			}
			window.Sources = refs
			out = append(out, window)
			if len(out) >= provider.EmbeddingMaxBatch || count+len(out) >= cfg.WindowCapacity {
				return out, nil
			}
		}
	}
	return out, nil
}

// AdoptKnowledgeEmbeddings atomically admits only still-current complete windows.
// A changed config/scope returns a conflict. Source withdrawal discards that result.
func (s *Store) AdoptKnowledgeEmbeddings(ctx context.Context, id string, windows []EmbeddingWindow, result *provider.EmbeddingResult) (int, error) {
	return s.adoptKnowledgeEmbeddings(ctx, id, windows, result, "")
}

func (s *Store) adoptKnowledgeEmbeddings(ctx context.Context, id string, windows []EmbeddingWindow, result *provider.EmbeddingResult, jobID string) (int, error) {
	cfg, err := s.GetKnowledgeEmbeddingConfig(ctx, id)
	if err != nil {
		return 0, err
	}
	vectors, err := encodeKnowledgeEmbeddingBatch(cfg, windows, result)
	if err != nil {
		return 0, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	revision, err := checkEmbeddingAdoptionCapacity(ctx, tx, id, cfg, windows, jobID)
	if err != nil {
		return 0, err
	}
	adopted := 0
	for i, window := range windows {
		ok, err := adoptEmbeddingWindow(ctx, tx, id, cfg, revision, window, vectors[i])
		if err != nil {
			return 0, err
		}
		if ok {
			adopted++
		}
	}
	if jobID != "" {
		if err := completeEmbeddingAdoptionJob(ctx, tx, jobID, adopted, len(windows)-adopted); err != nil {
			return 0, err
		}
	}
	if adopted > 0 {
		if _, err = tx.ExecContext(ctx, `UPDATE knowledge_embedding_state SET index_epoch=index_epoch+1 WHERE id=1`); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return adopted, nil
}

func encodeKnowledgeEmbeddingBatch(cfg *KnowledgeEmbeddingConfig, windows []EmbeddingWindow, result *provider.EmbeddingResult) ([][]byte, error) {
	if len(windows) < 1 || len(windows) > provider.EmbeddingMaxBatch || result == nil || len(result.Vectors) != len(windows) || result.Model != cfg.Model || result.Dimensions != cfg.Dimensions {
		return nil, ErrInvalidEditorialState
	}
	vectors := make([][]byte, len(windows))
	seen := map[string]bool{}
	for i, vec := range result.Vectors {
		key := fmt.Sprintf("%s:%d", windows[i].DocKey, windows[i].WindowNo)
		if len(vec) != cfg.Dimensions || seen[key] {
			return nil, ErrInvalidEditorialState
		}
		seen[key] = true
		encoded, err := encodeAdoptedEmbeddingVector(vec)
		if err != nil {
			return nil, err
		}
		vectors[i] = encoded
	}
	return vectors, nil
}

func encodeAdoptedEmbeddingVector(vec []float32) ([]byte, error) {
	var norm float64
	var maxAbs float32
	for _, v := range vec {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, ErrInvalidEditorialState
		}
		norm += float64(v) * float64(v)
		if a := float32(math.Abs(float64(v))); a > maxAbs {
			maxAbs = a
		}
	}
	if math.Abs(norm-1) > .0001 {
		return nil, ErrInvalidEditorialState
	}
	// Adopt the versioned compact payload: 4x fewer stored bytes and no
	// quantize pass on later loads. Rows written earlier stay readable.
	return encodeStoredSemanticVector(vec, maxAbs), nil
}

func checkEmbeddingAdoptionCapacity(ctx context.Context, tx *sql.Tx, id string, cfg *KnowledgeEmbeddingConfig, windows []EmbeddingWindow, jobID string) (int, error) {
	var err error
	if jobID != "" {
		if err = checkRunControl(ctx, tx, jobID); err != nil {
			return 0, err
		}
	}
	var enabled bool
	var revision int
	if err = tx.QueryRowContext(ctx, `SELECT enabled,revision FROM knowledge_embedding_configs WHERE id=?`, id).Scan(&enabled, &revision); err != nil {
		return 0, err
	}
	if !enabled || revision != cfg.Revision {
		return 0, ErrConflict
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_embedding_vectors WHERE config_id=?`, id).Scan(&count); err != nil {
		return 0, err
	}
	missing := 0
	for _, window := range windows {
		var exists int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_embedding_vectors WHERE config_id=? AND doc_key=? AND window_no=?`, id, window.DocKey, window.WindowNo).Scan(&exists); err != nil {
			return 0, err
		}
		if exists == 0 {
			missing++
		}
	}
	if count+missing > cfg.WindowCapacity {
		return 0, ErrInvalidEditorialState
	}
	return revision, nil
}

func adoptEmbeddingWindow(ctx context.Context, tx *sql.Tx, id string, cfg *KnowledgeEmbeddingConfig, revision int, window EmbeddingWindow, vector []byte) (bool, error) {
	if window.ScopeRevision != revision {
		return false, ErrConflict
	}
	args := embeddingSQLArgs(cfg)
	args = append(args, sql.Named("key", window.DocKey))
	var doc embeddingDocument
	err := tx.QueryRowContext(ctx, `SELECT d.key,d.revision,d.title,d.body,d.kind,d.object_id,d.source_type,d.source_id FROM knowledge_search_docs d WHERE d.key=:key AND `+embeddingDocumentQualified(), args...).Scan(&doc.key, &doc.revision, &doc.title, &doc.body, &doc.kind, &doc.objectID, &doc.sourceType, &doc.sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	matches, e := embeddingSourcesMatch(ctx, tx, doc, window.Sources)
	if e != nil {
		return false, e
	}
	if !matches {
		return false, nil
	}
	current, err := embeddingWindowsProfile(doc.key, doc.revision, doc.title, doc.body, revision, cfg.Profile)
	if err != nil || window.WindowNo < 0 || window.WindowNo >= len(current) || current[window.WindowNo].ContentHash != window.ContentHash || current[window.WindowNo].Input != window.Input || window.Revision != doc.revision {
		return false, nil
	}
	if err := storeAdoptedEmbeddingWindow(ctx, tx, id, cfg.Dimensions, window, vector, len(current)); err != nil {
		return false, err
	}
	return true, nil
}

func storeAdoptedEmbeddingWindow(ctx context.Context, tx *sql.Tx, id string, dimensions int, window EmbeddingWindow, vector []byte, windowCount int) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO knowledge_embedding_vectors(config_id,doc_key,window_no,revision,content_hash,dimensions,vector)VALUES(?,?,?,?,?,?,?) ON CONFLICT(config_id,doc_key,window_no) DO UPDATE SET revision=excluded.revision,content_hash=excluded.content_hash,dimensions=excluded.dimensions,vector=excluded.vector,created_at=datetime('now')`, id, window.DocKey, window.WindowNo, window.Revision, window.ContentHash, dimensions, vector)
	if err != nil {
		return err
	}
	var stored int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_embedding_vectors WHERE config_id=? AND doc_key=? AND revision=? AND dimensions=?`, id, window.DocKey, window.Revision, dimensions).Scan(&stored); err != nil {
		return err
	}
	if stored == windowCount {
		if _, err = tx.ExecContext(ctx, `DELETE FROM knowledge_embedding_events WHERE config_id=? AND doc_key=?`, id, window.DocKey); err != nil {
			return err
		}
	}
	return nil
}

func completeEmbeddingAdoptionJob(ctx context.Context, tx *sql.Tx, jobID string, adopted, discarded int) error {
	raw := fmt.Sprintf(`{"adopted":%d,"discarded":%d}`, adopted, discarded)
	updated, e := tx.ExecContext(ctx, `UPDATE processing_jobs SET result_json=?,result_state='complete',updated_at=datetime('now') WHERE id=? AND status IN('running','queued') AND result_state!='complete'`, raw, jobID)
	if e != nil {
		return e
	}
	n, _ := updated.RowsAffected()
	if n != 1 {
		return ErrConflict
	}
	return nil
}

// KnowledgeEmbeddingStatus 读取索引状态，不启动增量任务。
func (s *Store) KnowledgeEmbeddingStatus(ctx context.Context, id string) (*EmbeddingIndexStatus, error) {
	cfg, err := s.GetKnowledgeEmbeddingConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	status := &EmbeddingIndexStatus{Config: cfg}
	rows, err := s.DB.QueryContext(ctx, `SELECT source_type,source_id FROM knowledge_embedding_sources WHERE config_id=? ORDER BY source_type,source_id`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ref EmbeddingSource
		if err = rows.Scan(&ref.SourceType, &ref.SourceID); err != nil {
			rows.Close()
			return nil, err
		}
		status.Sources = append(status.Sources, ref)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_embedding_vectors v JOIN knowledge_search_docs d ON d.key=v.doc_key WHERE v.config_id=:config AND v.revision=d.revision AND `+embeddingDocumentQualified(), embeddingSQLArgs(cfg)...).Scan(&status.IndexedWindows); err != nil {
		return nil, err
	}
	if err = s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(ev.reason!='window_too_large'),0),COALESCE(SUM(ev.reason='window_too_large'),0) FROM knowledge_embedding_events ev JOIN knowledge_search_docs d ON d.key=ev.doc_key WHERE ev.config_id=:config AND ev.action='upsert' AND `+embeddingDocumentQualified(), embeddingSQLArgs(cfg)...).Scan(&status.PendingObjects, &status.SkippedObjects); err != nil {
		return nil, err
	}
	if err = s.DB.QueryRowContext(ctx, `SELECT delete_epoch FROM knowledge_embedding_state WHERE id=1`).Scan(&status.DeleteEpoch); err != nil {
		return nil, err
	}
	status.CapacityBlocked = status.IndexedWindows >= cfg.WindowCapacity
	return status, nil
}

// Frozen article provenance is compared as a complete set at dispatch and adopt.
func embeddingSourcesMatch(ctx context.Context, tx *sql.Tx, d embeddingDocument, frozen []EmbeddingSource) (bool, error) {
	if d.kind == "understanding" {
		rows, e := tx.QueryContext(ctx, understandingSourceRowsSQL(), d.objectID, d.objectID)
		if e != nil {
			return false, e
		}
		defer rows.Close()
		var actual []EmbeddingSource
		for rows.Next() {
			var r EmbeddingSource
			if e = rows.Scan(&r.SourceType, &r.SourceID); e != nil {
				return false, e
			}
			actual = append(actual, r)
		}
		if e = rows.Err(); e != nil {
			return false, e
		}
		if len(actual) != len(frozen) {
			return false, nil
		}
		seen := map[EmbeddingSource]bool{}
		for _, r := range frozen {
			if seen[r] {
				return false, nil
			}
			seen[r] = true
		}
		for _, r := range actual {
			if !seen[r] {
				return false, nil
			}
		}
		return true, nil
	}
	if d.kind != "article" {
		return len(frozen) == 1 && frozen[0].SourceType == d.sourceType && frozen[0].SourceID == d.sourceID, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT source_type,source_id FROM knowledge_article_material_refs WHERE article_id=? AND revision=? ORDER BY source_type,source_id`, d.objectID, d.revision)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	seen := map[EmbeddingSource]bool{}
	for _, ref := range frozen {
		if seen[ref] {
			return false, nil
		}
		seen[ref] = true
	}
	n := 0
	for rows.Next() {
		var ref EmbeddingSource
		if err = rows.Scan(&ref.SourceType, &ref.SourceID); err != nil {
			return false, err
		}
		if !seen[ref] {
			return false, nil
		}
		n++
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	return n > 0 && n == len(frozen), nil
}
