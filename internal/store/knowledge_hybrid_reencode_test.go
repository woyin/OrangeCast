package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/woyin/orangecast/internal/provider"
)

// legacyFloatPayload freezes a unit vector in the pre-compact float32 layout.
func legacyFloatPayload(values []float32) []byte {
	blob := make([]byte, len(values)*4)
	for i, v := range values {
		binary.LittleEndian.PutUint32(blob[i*4:], math.Float32bits(v))
	}
	return blob
}

// reencodeFixture seeds one document per payload and returns the config plus the
// payloads keyed by document key.
func reencodeFixture(t *testing.T, payloads map[string][]byte) *Store {
	t.Helper()
	s := newTestStore(t)
	client, err := provider.NewEmbeddingClient("benchmark-only", "https://benchmark.invalid/v1", "synthetic", 2048)
	if err != nil {
		t.Fatal(err)
	}
	cfg := client.Config()
	if err = s.RegisterKnowledgeEmbeddingConfig(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	doc, err := s.CreatePastedDocument(t.Context(), "固定来源", "记忆练习")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ChangeKnowledgeEmbeddingScope(t.Context(), cfg.ID, 1, true, []EmbeddingSource{{"document", doc.ID}}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	keys := make([]string, 0, len(payloads))
	for key := range payloads {
		keys = append(keys, key)
	}
	for _, key := range keys {
		if _, err = tx.Exec(`INSERT INTO knowledge_search_docs(key,kind,object_id,source_type,source_id,revision,title,body,created_at,updated_at)VALUES(?,'document',?,'document',?,1,'固定来源','记忆练习的条件','2026-10-01','2026-10-01')`, key, doc.ID, doc.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO knowledge_embedding_vectors(config_id,doc_key,window_no,revision,content_hash,dimensions,vector)VALUES(?,?,0,1,'synthetic',2048,?)`, cfg.ID, key, payloads[key]); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return s
}

// loadMatrix loads the cached matrix through the normal retrieval path.
func loadMatrix(t *testing.T, s *Store) (*knowledgeEmbeddingMatrix, error) {
	t.Helper()
	ctx := t.Context()
	var id string
	if err := s.DB.QueryRow(`SELECT id FROM knowledge_embedding_configs ORDER BY updated_at DESC LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	epoch, err := s.embeddingEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetKnowledgeEmbeddingConfig(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return s.embeddingMatrixFor(ctx, stored, KnowledgeSearchQuery{}, epoch)
}

// ranksFor loads the matrix through the normal path and ranks a fixed query.
func ranksFor(t *testing.T, s *Store, query []float32) []semanticDocumentRank {
	t.Helper()
	matrix, err := loadMatrix(t, s)
	if err != nil {
		t.Fatal(err)
	}
	ranks, err := semanticRanks(t.Context(), matrix, query)
	if err != nil {
		t.Fatal(err)
	}
	return ranks
}

// The maintenance pass converts stored float32 rows in bounded batches, resumes
// where the previous batch stopped and stops matching once every row is compact.
// Conversion must not change ranking: the loader already quantized these rows in
// memory, so the frozen payload scores identically.
func TestReencodeLegacySemanticVectorsConvertsInBatches(t *testing.T) {
	const dimensions = 2048
	payloads := map[string][]byte{}
	for i := 0; i < 5; i++ {
		payloads[fmt.Sprintf("legacy:%02d", i)] = legacyFloatPayload(syntheticUnitVector(dimensions, 100+i))
	}
	// A row that already uses the compact layout must stay byte-identical.
	oneHot := make([]float32, dimensions)
	oneHot[0] = 1
	payloads["compact:00"] = encodeStoredSemanticVector(oneHot, 1)
	s := reencodeFixture(t, payloads)
	ctx := t.Context()
	query := syntheticUnitVector(dimensions, 11)
	before := ranksFor(t, s, query)

	report, err := s.ReencodeLegacySemanticVectors(ctx, 3)
	if err != nil || report.Scanned != 3 || report.Reencoded != 3 || report.Invalid != 0 || !report.Remaining {
		t.Fatalf("第一批账目不符: %+v %v", report, err)
	}
	report, err = s.ReencodeLegacySemanticVectors(ctx, 3)
	if err != nil || report.Scanned != 2 || report.Reencoded != 2 || report.Invalid != 0 || report.Remaining {
		t.Fatalf("续批账目不符: %+v %v", report, err)
	}
	// Idempotent: nothing left to convert, so a further pass is a no-op.
	report, err = s.ReencodeLegacySemanticVectors(ctx, 3)
	if err != nil || report.Scanned != 0 || report.Reencoded != 0 || report.Remaining {
		t.Fatalf("完成后再跑不应改写: %+v %v", report, err)
	}

	for key, payload := range payloads {
		var stored []byte
		if err = s.DB.QueryRow(`SELECT vector FROM knowledge_embedding_vectors WHERE doc_key=?`, key).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if len(stored) != semanticVectorHeaderBytes+dimensions || string(stored[:4]) != string(semanticVectorMagic[:]) {
			t.Fatalf("%s 未改写为紧凑载荷: len=%d", key, len(stored))
		}
		if key == "compact:00" && string(stored) != string(payload) {
			t.Fatalf("既有紧凑行被改动: %s", key)
		}
	}
	after := ranksFor(t, s, query)
	if len(after) != len(before) {
		t.Fatalf("重编码改变候选数: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if before[i].Key != after[i].Key || math.Abs(before[i].Score-after[i].Score) > 1e-12 {
			t.Fatalf("重编码改变排序或分数: %+v -> %+v", before[i], after[i])
		}
	}
}

// A stored row that is not a valid unit vector must stay untouched and visible: the
// maintenance pass reports it instead of rewriting or hiding it.
func TestReencodeLegacySemanticVectorsReportsInvalidRows(t *testing.T) {
	const dimensions = 2048
	valid := syntheticUnitVector(dimensions, 21)
	broken := syntheticUnitVector(dimensions, 22)
	broken[0] *= 2
	payloads := map[string][]byte{
		"legacy:valid": legacyFloatPayload(valid),
		"legacy:bad":   legacyFloatPayload(broken),
	}
	s := reencodeFixture(t, payloads)
	ctx := t.Context()
	for pass, want := range []LegacyVectorReencodeReport{
		{Scanned: 2, Reencoded: 1, Invalid: 1, Remaining: true},
		{Scanned: 1, Reencoded: 0, Invalid: 1, Remaining: true},
	} {
		report, err := s.ReencodeLegacySemanticVectors(ctx, 10)
		if err != nil || report != want {
			t.Fatalf("第 %d 次账目不符: %+v %v", pass+1, report, err)
		}
	}
	var stored []byte
	if err := s.DB.QueryRow(`SELECT vector FROM knowledge_embedding_vectors WHERE doc_key='legacy:bad'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if string(stored) != string(payloads["legacy:bad"]) {
		t.Fatal("不合法行被改写")
	}
	// The loader still fails closed on it, so maintenance never masks corruption.
	if _, err := loadMatrix(t, s); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("损坏行未被装载路径拒绝: %v", err)
	}
}

// A non-positive batch size is a programming error, not "unbounded".
func TestReencodeLegacySemanticVectorsRejectsEmptyBatch(t *testing.T) {
	s := reencodeFixture(t, map[string][]byte{"legacy:00": legacyFloatPayload(syntheticUnitVector(2048, 31))})
	if _, err := s.ReencodeLegacySemanticVectors(t.Context(), 0); !errors.Is(err, errEmbeddingBatchLimit) {
		t.Fatalf("limit=0 未被拒绝: %v", err)
	}
	var stored []byte
	if err := s.DB.QueryRow(`SELECT vector FROM knowledge_embedding_vectors WHERE doc_key='legacy:00'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2048*4 {
		t.Fatal("拒绝批量为零时不应改动存量行")
	}
}
