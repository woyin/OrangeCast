package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/woyin/orangecast/internal/provider"
	"math"
	"strings"

	"github.com/woyin/orangecast/internal/models"
)

func (s *Store) prepareNoteAnchor(ctx context.Context, note *models.OwnerNote, citations, references []string) (string, error) {
	a := models.NoteAnchor{}
	if note.AnchorJSON != "" && json.Unmarshal([]byte(note.AnchorJSON), &a) != nil {
		return "", ErrInvalidEditorialState
	}
	ids := citations
	if note.Kind == "owner_reflection" {
		ids = references
	}
	if !validNoteAnchor(a, ids) {
		return "", ErrInvalidEditorialState
	}
	if len(ids) == 0 && (note.AnchorJSON == "" || strings.TrimSpace(note.AnchorJSON) == "{}") {
		a.NoPosition = true
	}
	snap, audio, docs, err := s.resolveNoteAnchorSnapshot(ctx, note, a)
	if err != nil {
		if !canOmitNoteAnchorSnapshot(a, ids, err) {
			return "", err
		}
	} else {
		a.SnapshotID, a.Version, a.SegmentIDs = snap.ID, snap.ContentVersion, ids
		if err := s.validateNoteAnchorSnapshot(ctx, a, snap); err != nil {
			return "", err
		}
		if len(ids) > 0 && note.AnchorJSON == "" {
			setNoteAnchorPosition(&a, ids[0], audio, docs)
		}
	}
	raw, err := json.Marshal(a)
	return string(raw), err
}

func canOmitNoteAnchorSnapshot(a models.NoteAnchor, ids []string, err error) bool {
	return len(ids) == 0 && a.SnapshotID == "" && (errors.Is(err, ErrInvalidEditorialState) || errors.Is(err, ErrNotFound))
}

func validNoteAnchor(a models.NoteAnchor, ids []string) bool {
	if math.IsNaN(a.Position) || math.IsInf(a.Position, 0) || a.Position < 0 {
		return false
	}
	if a.NoPosition && (len(ids) > 0 || a.Position != 0 || a.Mode != "" || a.PlanID != "" || a.PlanVersion != 0 || a.AudioSHA256 != "") {
		return false
	}
	return validNoteAnchorMode(a)
}

func validNoteAnchorMode(a models.NoteAnchor) bool {
	if len(a.AudioSHA256) > 128 || len(a.PlanID) > 200 || a.PlanVersion < 0 {
		return false
	}
	switch a.Mode {
	case "dj":
		return a.PlanID != "" && a.PlanVersion >= 1
	case "", "original", "excerpt":
		return a.PlanID == "" && a.PlanVersion == 0
	default:
		return false
	}
}

func (s *Store) resolveNoteAnchorSnapshot(ctx context.Context, note *models.OwnerNote, a models.NoteAnchor) (*models.SourceSnapshot, []provider.Segment, []models.DocumentSegment, error) {
	if a.SnapshotID != "" && note.Kind == "owner_reflection" {
		snap, audio, docs, err := s.SnapshotContent(ctx, a.SnapshotID)
		if err != nil {
			return nil, nil, nil, err
		}
		if string(snap.SourceType) != note.SourceType || snap.SourceID != note.SourceID || snap.ContentVersion != a.Version {
			return nil, nil, nil, ErrInvalidEditorialState
		}
		return snap, audio, docs, nil
	}
	snap, err := s.FreezeSourceSnapshot(ctx, models.SourceType(note.SourceType), note.SourceID)
	if err != nil {
		return nil, nil, nil, err
	}
	if a.SnapshotID != "" && (a.SnapshotID != snap.ID || a.Version != snap.ContentVersion) {
		return nil, nil, nil, fmt.Errorf("%w: 来源版本已改变，保留草稿并重新选择依据", ErrConflict)
	}
	_, audio, docs, err := s.SnapshotContent(ctx, snap.ID)
	return snap, audio, docs, err
}

func (s *Store) validateNoteAnchorSnapshot(ctx context.Context, a models.NoteAnchor, snap *models.SourceSnapshot) error {
	if a.AudioSHA256 != "" && (snap.AudioSHA256 == "" || a.AudioSHA256 != snap.AudioSHA256) {
		return fmt.Errorf("%w: 笔记原音身份与冻结快照不符", ErrInvalidEditorialState)
	}
	if a.Mode != "dj" {
		return nil
	}
	plan, e := s.GetDJPlan(ctx, a.PlanID)
	if e != nil {
		return e
	}
	var frozen struct {
		ID string `json:"source_snapshot_id"`
	}
	if json.Unmarshal([]byte(plan.InputSnapshotJSON), &frozen) != nil || plan.SourceType != snap.SourceType || plan.SourceID != snap.SourceID || plan.Version != a.PlanVersion || frozen.ID != snap.ID {
		return ErrInvalidEditorialState
	}
	return nil
}

func setNoteAnchorPosition(a *models.NoteAnchor, id string, audio []provider.Segment, docs []models.DocumentSegment) {
	for _, seg := range audio {
		if seg.ID == id {
			a.Position = seg.Start
			break
		}
	}
	for _, seg := range docs {
		if seg.ID == id {
			a.Position = float64(seg.Position)
			break
		}
	}
}

func (s *Store) validateNoteReferences(ctx context.Context, note *models.OwnerNote, ids []string) (bool, error) {
	var a models.NoteAnchor
	if json.Unmarshal([]byte(note.AnchorJSON), &a) != nil || a.SnapshotID == "" {
		return s.ValidateSourceCitations(ctx, models.SourceType(note.SourceType), note.SourceID, ids)
	}
	snap, audio, docs, err := s.SnapshotContent(ctx, a.SnapshotID)
	if err != nil {
		return false, err
	}
	if snap.SourceID != note.SourceID || string(snap.SourceType) != note.SourceType || snap.ContentVersion != a.Version {
		return false, ErrInvalidEditorialState
	}
	valid := map[string]bool{}
	for _, seg := range audio {
		valid[seg.ID] = true
	}
	for _, seg := range docs {
		valid[seg.ID] = true
	}
	for _, id := range ids {
		if !valid[id] {
			return false, nil
		}
	}
	return true, nil
}

// ListOwnerNoteRevisions returns only the content versions actually preserved.
func (s *Store) ListOwnerNoteRevisions(ctx context.Context, noteID string) ([]*models.OwnerNote, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT note_id,revision,source_type,source_id,kind,content,citations_json,references_json,anchor_json,created_at FROM owner_note_revisions WHERE note_id=? ORDER BY revision DESC`, noteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.OwnerNote
	for rows.Next() {
		n := &models.OwnerNote{}
		if err := rows.Scan(&n.ID, &n.Revision, &n.SourceType, &n.SourceID, &n.Kind, &n.Content, &n.CitationsJSON, &n.ReferencesJSON, &n.AnchorJSON, &n.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
