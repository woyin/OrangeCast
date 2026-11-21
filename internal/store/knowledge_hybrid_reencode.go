package store

import (
	"context"
	"errors"
)

// errEmbeddingBatchLimit rejects a non-positive maintenance batch size instead of
// silently turning "no limit" into an unbounded rewrite.
var errEmbeddingBatchLimit = errors.New("embedding reencode batch limit must be positive")

// LegacyVectorReencodeReport records one bounded maintenance pass over stored
// float32 rows.
type LegacyVectorReencodeReport struct {
	Scanned   int
	Reencoded int
	Invalid   int
	Remaining bool
}

// ReencodeLegacySemanticVectors rewrites stored float32 rows in place to the
// compact OCV1 payload, one bounded batch per call.
//
// The cursor is the layout predicate itself: a rewritten row keeps its identity and
// only its payload changes, so it stops matching the query and a rerun after an
// interruption resumes from the first unconverted row. Each batch is a single
// transaction, and every update is guarded by the payload it read, so a concurrent
// adoption is never overwritten. Vectors already live in the database; this path
// never requests an embedding and never changes admission or quality gates. A row
// whose components are not a valid unit vector stays unconverted and is counted as
// Invalid, so a caller reports corruption instead of masking it.
func (s *Store) ReencodeLegacySemanticVectors(ctx context.Context, limit int) (LegacyVectorReencodeReport, error) {
	var report LegacyVectorReencodeReport
	if limit < 1 {
		return report, errEmbeddingBatchLimit
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT rowid,dimensions,vector FROM knowledge_embedding_vectors WHERE length(vector)=dimensions*4 ORDER BY rowid LIMIT ?`, limit)
	if err != nil {
		return report, err
	}
	type legacyRow struct {
		rowID      int64
		dimensions int
		blob       []byte
	}
	var pending []legacyRow
	for rows.Next() {
		var row legacyRow
		if err = rows.Scan(&row.rowID, &row.dimensions, &row.blob); err != nil {
			rows.Close()
			return report, err
		}
		pending = append(pending, row)
		report.Scanned++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return report, err
	}
	var scratch []float32
	for _, row := range pending {
		if len(scratch) != row.dimensions {
			scratch = make([]float32, row.dimensions)
		}
		maxAbs, decodeErr := decodeEmbeddingVectorInto(row.blob, scratch)
		if decodeErr != nil {
			report.Invalid++
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE knowledge_embedding_vectors SET vector=? WHERE rowid=? AND vector=?`, encodeStoredSemanticVector(scratch, maxAbs), row.rowID, row.blob); err != nil {
			return report, err
		}
		report.Reencoded++
	}
	if err = tx.Commit(); err != nil {
		return report, err
	}
	var remaining int
	if err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM knowledge_embedding_vectors WHERE length(vector)=dimensions*4 LIMIT 1)`).Scan(&remaining); err != nil {
		return report, err
	}
	report.Remaining = remaining > 0
	return report, nil
}
