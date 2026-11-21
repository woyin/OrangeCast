package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

// testCompactSemanticVector encodes a fixture vector exactly as the loader does.
func testCompactSemanticVector(values ...float32) compactSemanticVector {
	codes := make([]int8, len(values))
	var maxAbs float32
	for _, v := range values {
		if a := float32(math.Abs(float64(v))); a > maxAbs {
			maxAbs = a
		}
	}
	return encodeSemanticVector(codes, values, maxAbs)
}

// syntheticUnitVector builds a deterministic unit vector so quantized and exact
// scores can be compared without any model, credential or network call.
func syntheticUnitVector(dimensions, seed int) []float32 {
	values := make([]float32, dimensions)
	state := uint32(seed*2654435761 + 1)
	var norm float64
	for i := range values {
		state = state*1664525 + 1013904223
		values[i] = float32(float64(state>>8)/float64(1<<24) - .5)
		norm += float64(values[i]) * float64(values[i])
	}
	norm = math.Sqrt(norm)
	for i := range values {
		values[i] = float32(float64(values[i]) / norm)
	}
	return values
}

func exactDot(a, b []float32) float64 {
	var dot float64
	for i, v := range a {
		dot += float64(v) * float64(b[i])
	}
	return dot
}

// Retrieved order must survive the compact form: near-query documents keep the
// top ranks and every score stays within one int8 step per dimension.
func TestSemanticCompactVectorScoreFidelity(t *testing.T) {
	const dimensions, documents = 2048, 400
	query := syntheticUnitVector(dimensions, 11)
	exact := make([]float64, documents)
	compact := make([]float64, documents)
	for i := 0; i < documents; i++ {
		vector := syntheticUnitVector(dimensions, 100+i)
		if i%2 == 0 {
			// Even documents sit at known angles from the query, so relevant
			// material keeps ordered cosine margins instead of exact near-ties.
			orthogonal := syntheticUnitVector(dimensions, 5000+i)
			var projection float64
			for j, v := range orthogonal {
				projection += float64(v) * float64(query[j])
			}
			var norm float64
			for j := range orthogonal {
				orthogonal[j] = float32(float64(orthogonal[j]) - projection*float64(query[j]))
				norm += float64(orthogonal[j]) * float64(orthogonal[j])
			}
			norm = math.Sqrt(norm)
			angle := .05 + .03*float64(i/2)
			for j := range vector {
				vector[j] = float32(math.Cos(angle)*float64(query[j]) + math.Sin(angle)*float64(orthogonal[j])/norm)
			}
		}
		exact[i] = exactDot(vector, query)
		compact[i] = compactSemanticScore(testCompactSemanticVector(vector...), query)
	}
	var maxErr float64
	for i := range exact {
		maxErr = math.Max(maxErr, math.Abs(exact[i]-compact[i]))
	}
	if maxErr > 1e-3 {
		t.Fatalf("quantized score error %.6g exceeds one int8 step bound", maxErr)
	}
	order := func(scores []float64) []int {
		keys := make([]int, len(scores))
		for i := range keys {
			keys[i] = i
		}
		sort.Slice(keys, func(a, b int) bool {
			if scores[keys[a]] == scores[keys[b]] {
				return keys[a] < keys[b]
			}
			return scores[keys[a]] > scores[keys[b]]
		})
		return keys
	}
	exactOrder, compactOrder := order(exact), order(compact)
	if exactOrder[0] != compactOrder[0] {
		t.Fatalf("top hit changed: exact=%d compact=%d", exactOrder[0], compactOrder[0])
	}
	top := map[int]bool{}
	for _, key := range exactOrder[:20] {
		top[key] = true
	}
	for _, key := range compactOrder[:20] {
		if !top[key] {
			t.Fatalf("top-20 membership changed at %d", key)
		}
	}
	t.Logf("max score error %.3g, top-20 identical, top score %.4f", maxErr, exact[exactOrder[0]])
}

// Encoding runs once per dimension during cold loading, so its cost is reported
// next to the retrieval benchmark instead of being assumed negligible.
func BenchmarkSemanticEncodeVector2048(b *testing.B) {
	vector := syntheticUnitVector(2048, 3)
	codes := make([]int8, 2048)
	var maxAbs float32
	for _, v := range vector {
		maxAbs = max(maxAbs, float32(math.Abs(float64(v))))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		encodeSemanticVector(codes, vector, maxAbs)
	}
}

// Stored float32 blobs stay readable: the loader quantizes in memory only, so an
// existing index and its storage layout need no migration or backfill.
func TestSemanticMatrixReadsLegacyFloatVectors(t *testing.T) {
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
	blob := make([]byte, 2048*4)
	binary.LittleEndian.PutUint32(blob, math.Float32bits(1))
	const windows = 8
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < windows; i++ {
		key := fmt.Sprintf("legacy:%02d", i)
		if _, err = tx.Exec(`INSERT INTO knowledge_search_docs(key,kind,object_id,source_type,source_id,revision,title,body,created_at,updated_at)VALUES(?,'document',?,'document',?,1,'固定来源','记忆练习的条件','2026-10-01','2026-10-01')`, key, doc.ID, doc.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO knowledge_embedding_vectors(config_id,doc_key,window_no,revision,content_hash,dimensions,vector)VALUES(?,?,0,1,'synthetic',2048,?)`, cfg.ID, key, blob); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	epoch, err := s.embeddingEpoch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetKnowledgeEmbeddingConfig(t.Context(), cfg.ID)
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := s.embeddingMatrixFor(t.Context(), stored, KnowledgeSearchQuery{}, epoch)
	if err != nil {
		t.Fatal(err)
	}
	if len(matrix.Entries) != windows || matrix.Objects != windows {
		t.Fatalf("legacy windows not loaded: %+v", matrix)
	}
	for _, entry := range matrix.Entries {
		if len(entry.Compact.Codes) != 2048 || entry.Compact.Scale <= 0 {
			t.Fatalf("window not compacted: dims=%d scale=%v", len(entry.Compact.Codes), entry.Compact.Scale)
		}
	}
	query := make([]float32, 2048)
	query[0] = 1
	ranks, err := semanticRanks(t.Context(), matrix, query)
	if err != nil || len(ranks) != windows || math.Abs(ranks[0].Score-1) > 1e-5 {
		t.Fatalf("legacy vector scoring failed: %v %v", ranks, err)
	}
	var blobBytes int
	if err = s.DB.QueryRow(`SELECT length(vector) FROM knowledge_embedding_vectors WHERE config_id=? LIMIT 1`, cfg.ID).Scan(&blobBytes); err != nil || blobBytes != 2048*4 {
		t.Fatal("stored float32 layout changed", blobBytes, err)
	}
}

// Adoption writes the versioned compact payload; an older float32 row in the same
// index still loads, and a damaged payload fails closed instead of scoring garbage.
func TestSemanticAdoptedRowsUseCompactPayload(t *testing.T) {
	s, cfg, doc := embeddingIndexFixture(t)
	ctx := t.Context()
	enableEmbeddingDoc(t, s, cfg, doc)
	windows, err := s.PrepareKnowledgeEmbeddingBatch(ctx, cfg.ID)
	if err != nil || len(windows) == 0 {
		t.Fatal(len(windows), err)
	}
	if _, err = s.AdoptKnowledgeEmbeddings(ctx, cfg.ID, windows, fakeEmbeddingResult(cfg, windows)); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err = s.DB.QueryRowContext(ctx, "SELECT vector FROM knowledge_embedding_vectors WHERE config_id=? LIMIT 1", cfg.ID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != semanticVectorHeaderBytes+cfg.Dimensions || string(payload[:4]) != string(semanticVectorMagic[:]) {
		t.Fatalf("adopted row not compact: len=%d dims=%d", len(payload), cfg.Dimensions)
	}
	epoch, err := s.embeddingEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetKnowledgeEmbeddingConfig(ctx, cfg.ID)
	if err != nil {
		t.Fatal(err)
	}
	matrix, err := s.embeddingMatrixFor(ctx, stored, KnowledgeSearchQuery{}, epoch)
	if err != nil || len(matrix.Entries) != len(windows) {
		t.Fatalf("%+v %v", matrix, err)
	}
	for _, entry := range matrix.Entries {
		if len(entry.Compact.Codes) != cfg.Dimensions || entry.Compact.Scale <= 0 {
			t.Fatalf("compact row not decoded: %+v", entry.Compact)
		}
	}

	// A damaged scale must be rejected: the code squares no longer reproduce the
	// recorded norm.
	corrupted := append([]byte(nil), payload...)
	binary.LittleEndian.PutUint32(corrupted[6:], math.Float32bits(math.Float32frombits(binary.LittleEndian.Uint32(payload[6:]))*4))
	if _, err = s.DB.ExecContext(ctx, "UPDATE knowledge_embedding_vectors SET vector=? WHERE config_id=?", corrupted, cfg.ID); err != nil {
		t.Fatal(err)
	}
	// The vector trigger advances the index epoch, so the damaged row bypasses the
	// cached matrix and the loader must reject it.
	if epoch, err = s.embeddingEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.embeddingMatrixFor(ctx, stored, KnowledgeSearchQuery{}, epoch); !errors.Is(err, ErrInvalidEditorialState) {
		t.Fatalf("damaged payload accepted: %v", err)
	}
	if _, err = s.DB.ExecContext(ctx, "UPDATE knowledge_embedding_vectors SET vector=? WHERE config_id=?", payload, cfg.ID); err != nil {
		t.Fatal(err)
	}
	if epoch, err = s.embeddingEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.embeddingMatrixFor(ctx, stored, KnowledgeSearchQuery{}, epoch); err != nil {
		t.Fatalf("restored payload rejected: %v", err)
	}
}

// Prewarming must follow the active config, admission and quality report, and it
// must report what it did instead of loading vectors for an unadmitted index.
func TestSemanticPrewarmFollowsAdmissionAndReport(t *testing.T) {
	s, cfg, doc := embeddingIndexFixture(t)
	ctx := t.Context()
	enableEmbeddingDoc(t, s, cfg, doc)
	windows, err := s.PrepareKnowledgeEmbeddingBatch(ctx, cfg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AdoptKnowledgeEmbeddings(ctx, cfg.ID, windows, fakeEmbeddingResult(cfg, windows)); err != nil {
		t.Fatal(err)
	}
	report, err := s.PrewarmKnowledgeEmbeddingMatrixReport(ctx)
	if err != nil || report == nil || !strings.Contains(report.Skipped, "准入") {
		t.Fatalf("unadmitted index prewarmed: %+v %v", report, err)
	}
	s.embeddingMatrixMu.Lock()
	loaded := s.embeddingMatrix
	s.embeddingMatrixMu.Unlock()
	if loaded != nil {
		t.Fatal("prewarm loaded vectors before admission")
	}

	saved, err := s.SaveKnowledgeEmbeddingQualityReport(ctx, cfg.ID, qualityGateFixture(t, s, cfg.ID))
	if err != nil || !saved.Passed {
		t.Fatal(saved, err)
	}
	if err = s.SetKnowledgeSemanticEnabled(ctx, cfg.ID, 2, true); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	report, err = s.PrewarmKnowledgeEmbeddingMatrixReport(ctx)
	if err != nil || report == nil || report.Skipped != "" || report.Windows != 2 || report.Encoding != semanticVectorEncoding || report.ConfigID != cfg.ID {
		t.Fatalf("admitted index not prewarmed: %+v %v", report, err)
	}
	if report.Duration <= 0 || report.Duration > time.Since(started)+time.Second {
		t.Fatalf("prewarm duration not measured: %v", report.Duration)
	}

	// A report that no longer matches the current identity must block prewarming.
	s.embeddingMatrixMu.Lock()
	s.embeddingMatrix = nil
	s.embeddingMatrixMu.Unlock()
	if err = s.SetModelPrice(ctx, models.ModelPrice{Provider: cfg.Provider, Model: cfg.Model, InputCentsPerMillion: 1}); err != nil {
		t.Fatal(err)
	}
	report, err = s.PrewarmKnowledgeEmbeddingMatrixReport(ctx)
	if err != nil || report == nil || !strings.Contains(report.Skipped, "失效") {
		t.Fatalf("stale report prewarmed: %+v %v", report, err)
	}
	s.embeddingMatrixMu.Lock()
	loaded = s.embeddingMatrix
	s.embeddingMatrixMu.Unlock()
	if loaded != nil {
		t.Fatal("prewarm ignored a stale quality report")
	}
}
