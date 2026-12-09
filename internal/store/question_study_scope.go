package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

// FreezeQuestionStudyScope is an explicit admission preparation, never a GET.
// It loads bounded current bodies only after confirmed-membership and provider
// authorization filters; the admission transaction rechecks frozen identities.
func (s *Store) FreezeQuestionStudyScope(ctx context.Context, sessionID, input, providerName string, selectedKeys []string) (*provider.QuestionStudyScope, error) {
	if strings.TrimSpace(input) == "" || len(input) > 8192 || !utf8.ValidString(input) {
		return nil, ErrInvalidEditorialState
	}
	session, err := s.GetQuestionStudySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	question, err := s.FreezeLearningQuestion(ctx, session.QuestionID, false)
	if err != nil {
		return nil, err
	}
	selected, err := questionStudySelectedKeys(selectedKeys)
	if err != nil {
		return nil, err
	}
	result, err := s.Retrieve(ctx, KnowledgeRetrieveQuery{Purpose: RetrieveExternal, Search: KnowledgeSearchQuery{Question: question, SendProvider: providerName, MetadataOnly: true, PerPage: 200}})
	if err != nil {
		return nil, err
	}
	scope := &provider.QuestionStudyScope{Version: provider.QuestionStudyPromptVersion, Question: question, OwnerInput: input, Materials: []provider.QuestionStudyMaterial{}, History: []provider.QuestionStudyHistoryItem{}, Omissions: []string{}}
	if err := s.collectQuestionStudyMaterials(ctx, scope, result.Hits, result.Total, providerName, selected); err != nil {
		return nil, err
	}
	if err := s.collectQuestionStudyHistory(ctx, scope, sessionID, providerName); err != nil {
		return nil, err
	}
	if len(scope.Materials) == 0 {
		return scope, fmt.Errorf("%w: 没有可用的已确认且可外发材料。%s", ErrInvalidEditorialState, strings.Join(scope.Omissions, "；"))
	}
	if _, err = provider.QuestionStudyMessages(*scope); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidEditorialState, err)
	}
	return scope, nil
}

func questionStudySelectedKeys(selectedKeys []string) (map[string]bool, error) {
	selected := map[string]bool{}
	if len(selectedKeys) > 20 {
		return nil, ErrInvalidEditorialState
	}
	for _, key := range selectedKeys {
		if key == "" || len(key) > 300 || selected[key] {
			return nil, ErrInvalidEditorialState
		}
		selected[key] = true
	}
	return selected, nil
}

func (s *Store) collectQuestionStudyMaterials(ctx context.Context, scope *provider.QuestionStudyScope, hits []KnowledgeSearchHit, total int, providerName string, selected map[string]bool) error {
	if total > len(hits) {
		scope.Omissions = append(scope.Omissions, "确认范围超过200个候选；仅读取有界候选元数据")
	}
	found := map[string]bool{}
	sources := map[string]bool{}
	materialBytes := 0
	for _, hit := range hits {
		if len(selected) > 0 && !selected[hit.Key] {
			continue
		}
		found[hit.Key] = true
		sourceKey := hit.SourceType + ":" + hit.SourceID
		material, omission, err := s.loadQuestionStudyCandidate(ctx, hit, providerName, sourceKey, len(scope.Materials), sources)
		if err != nil {
			return err
		}
		if omission != "" {
			scope.Omissions = appendOnce(scope.Omissions, omission)
			continue
		}
		materialSourceKeys, err := s.questionStudyMaterialSourceKeys(ctx, material, sourceKey)
		if err != nil {
			return err
		}
		materialBytes += appendQuestionStudyMaterial(scope, material, sources, materialSourceKeys, materialBytes)
	}
	for key := range selected {
		if !found[key] {
			return fmt.Errorf("%w: 所选材料不在当前已确认且可外发的范围", ErrConflict)
		}
	}
	return nil
}

func (s *Store) loadQuestionStudyCandidate(ctx context.Context, hit KnowledgeSearchHit, providerName, sourceKey string, materialCount int, sources map[string]bool) (*provider.QuestionStudyMaterial, string, error) {
	if materialCount >= 20 {
		return nil, "材料超过20项，剩余对象未外发", nil
	}
	if hit.SourceID != "" && !sources[sourceKey] && len(sources) >= 8 {
		return nil, "材料超过8个来源，剩余来源未外发", nil
	}
	material, err := s.freezeQuestionStudyMaterial(ctx, hit, providerName)
	if errors.Is(err, errQuestionStudyMaterialCapacity) {
		return nil, "完整材料超过上下文容量，未截断或外发该材料", nil
	}
	if errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrSnapshotInvalidated) {
		return nil, "部分材料版本、依据或外发权限已失效，未外发", nil
	}
	if err != nil {
		return nil, "", err
	}
	return material, "", nil
}

func (s *Store) questionStudyMaterialSourceKeys(ctx context.Context, material *provider.QuestionStudyMaterial, sourceKey string) ([]string, error) {
	if material.Understanding == nil {
		return []string{sourceKey}, nil
	}
	var materialSourceKeys []string
	rows, e := s.DB.QueryContext(ctx, understandingSourceRowsSQL(), material.Understanding.ID, material.Understanding.ID)
	if e != nil {
		return nil, e
	}
	for rows.Next() {
		var kind, id string
		if e = rows.Scan(&kind, &id); e != nil {
			rows.Close()
			return nil, e
		}
		materialSourceKeys = append(materialSourceKeys, kind+":"+id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	return materialSourceKeys, nil
}

func appendQuestionStudyMaterial(scope *provider.QuestionStudyScope, material *provider.QuestionStudyMaterial, sources map[string]bool, materialSourceKeys []string, materialBytes int) int {
	additional := 0
	for _, key := range materialSourceKeys {
		if !sources[key] {
			additional++
		}
	}
	if len(sources)+additional > 8 {
		scope.Omissions = appendOnce(scope.Omissions, "理解Reference聚合超过8个实际来源，未外发该材料")
		return 0
	}
	raw, _ := json.Marshal(material)
	if len(raw) > 10*1024 || materialBytes+len(raw) > 40*1024 {
		scope.Omissions = appendOnce(scope.Omissions, "完整材料超过上下文容量，未截断或外发该材料")
		return 0
	}
	for _, key := range materialSourceKeys {
		sources[key] = true
	}
	scope.Materials = append(scope.Materials, *material)
	return len(raw)
}

func (s *Store) collectQuestionStudyHistory(ctx context.Context, scope *provider.QuestionStudyScope, sessionID, providerName string) error {
	history, err := s.QuestionStudyHistory(ctx, sessionID)
	if err != nil {
		return err
	}
	if len(history) > 6 {
		scope.Omissions = append(scope.Omissions, "仅采用最近6轮已接受历史，较早轮未外发")
		history = history[len(history)-6:]
	}
	for _, turn := range history {
		item, err := s.freezeQuestionStudyHistoryItem(ctx, turn, providerName)
		if err != nil {
			return err
		}
		if item == nil {
			scope.Omissions = appendOnce(scope.Omissions, "历史回答的来源现已限制外发，该轮未外发")
			continue
		}
		scope.History = append(scope.History, *item)
	}
	return nil
}

func (s *Store) freezeQuestionStudyHistoryItem(ctx context.Context, turn QuestionStudyTurn, providerName string) (*provider.QuestionStudyHistoryItem, error) {
	refs, err := s.questionStudyHistorySources(ctx, turn.ID)
	if err != nil {
		return nil, err
	}
	understandingDependencies, err := s.questionStudyHistoryUnderstandings(ctx, turn.ID)
	if err != nil {
		return nil, err
	}
	allowed := len(refs) > 0 || len(understandingDependencies) > 0
	for _, m := range understandingDependencies {
		if e := checkUnderstandingMaterialReader(ctx, s.DB, providerName, m); e != nil {
			allowed = false
		}
	}
	for _, ref := range refs {
		ok, e := s.canSendQuestionStudySource(ctx, QuestionStudySource{ref.SourceType, ref.SourceID}, providerName)
		if e != nil {
			return nil, e
		}
		if !ok {
			allowed = false
			break
		}
	}
	if !allowed {
		return nil, nil
	}
	item := provider.QuestionStudyHistoryItem{UnderstandingDependencies: understandingDependencies, Ordinal: turn.Ordinal, OwnerInput: turn.OwnerInput, AcceptedJSON: turn.AcceptedJSON}
	for _, ref := range refs {
		item.SourceDependencies = append(item.SourceDependencies, provider.QuestionStudySourceDependency{SourceType: ref.SourceType, SourceID: ref.SourceID})
	}
	return &item, nil
}

func (s *Store) questionStudyHistorySources(ctx context.Context, turnID string) ([]QuestionStudySource, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT source_type,source_id FROM question_study_sources WHERE turn_id=?`, turnID)
	if err != nil {
		return nil, err
	}
	var refs []QuestionStudySource
	for rows.Next() {
		var ref QuestionStudySource
		if err = rows.Scan(&ref.SourceType, &ref.SourceID); err != nil {
			break
		}
		refs = append(refs, ref)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	return refs, nil
}

func (s *Store) questionStudyHistoryUnderstandings(ctx context.Context, turnID string) ([]provider.KnowledgeMaterial, error) {
	var dependenciesJSON string
	if e := s.DB.QueryRowContext(ctx, `SELECT COALESCE(json_group_array(json(frozen_json)),'[]') FROM question_study_understandings WHERE turn_id=?`, turnID).Scan(&dependenciesJSON); e != nil {
		return nil, e
	}
	var understandingDependencies []provider.KnowledgeMaterial
	if json.Unmarshal([]byte(dependenciesJSON), &understandingDependencies) != nil {
		return nil, ErrConflict
	}
	return understandingDependencies, nil
}
func appendOnce(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

var errQuestionStudyMaterialCapacity = errors.New("question study material capacity")

func (s *Store) freezeQuestionStudyMaterial(ctx context.Context, hit KnowledgeSearchHit, name string) (*provider.QuestionStudyMaterial, error) {
	if hit.Kind == "understanding" {
		return s.freezeQuestionStudyUnderstanding(ctx, hit, name)
	}
	allowed, err := s.canSendQuestionStudySource(ctx, QuestionStudySource{hit.SourceType, hit.SourceID}, name)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrConflict
	}
	var body string
	var revision int
	err = s.DB.QueryRowContext(ctx, `SELECT substr(body,1,10241),revision FROM knowledge_search_docs WHERE key=? AND visibility='current'`, hit.Key).Scan(&body, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(body) > 10*1024 {
		return nil, errQuestionStudyMaterialCapacity
	}
	if revision != hit.Revision {
		return nil, ErrConflict
	}
	material := &provider.QuestionStudyMaterial{Key: hit.Key, Kind: hit.Kind, SourceType: hit.SourceType, SourceID: hit.SourceID, Revision: revision, Content: body}
	refs, capturedSnapshot, err := s.questionStudyMaterialReferences(ctx, hit)
	if err != nil {
		return nil, err
	}
	if hit.Kind != "owner_reflection" && len(refs) == 0 {
		return nil, ErrConflict
	}
	if len(refs) > 20 {
		return nil, ErrConflict
	}
	if len(refs) > 0 {
		if err := s.freezeQuestionStudyMaterialSegments(ctx, hit, material, refs, capturedSnapshot); err != nil {
			return nil, err
		}
	}
	material.ContentHash = provider.QuestionStudyMaterialHash(*material)
	return material, nil
}

func (s *Store) freezeQuestionStudyUnderstanding(ctx context.Context, hit KnowledgeSearchHit, name string) (*provider.QuestionStudyMaterial, error) {
	m, e := s.UnderstandingKnowledgeMaterial(ctx, hit.ObjectID, name)
	if e != nil {
		return nil, e
	}
	if m == nil || m.Version != hit.Revision {
		return nil, ErrConflict
	}
	v := &provider.QuestionStudyMaterial{Key: hit.Key, Kind: "understanding", Revision: m.Version, Content: m.Content, Understanding: m, Segments: []provider.KnowledgeEvidenceSegment{}}
	v.ContentHash = provider.QuestionStudyMaterialHash(*v)
	return v, nil
}

func (s *Store) questionStudyMaterialReferences(ctx context.Context, hit KnowledgeSearchHit) ([]string, string, error) {
	switch hit.Kind {
	case "original", "document":
		return []string{hit.SegmentID}, "", nil
	case "source_note", "owner_reflection":
		return s.questionStudyNoteReferences(ctx, hit)
	case "keypoint":
		refs, err := s.questionStudyKeypointReferences(ctx, hit)
		return refs, "", err
	default:
		return nil, "", ErrConflict
	}
}

func (s *Store) questionStudyNoteReferences(ctx context.Context, hit KnowledgeSearchHit) ([]string, string, error) {
	var refs []string
	capturedSnapshot := ""
	note, err := s.GetOwnerNote(ctx, hit.ObjectID)
	if err != nil {
		return nil, "", err
	}
	if note.Revision != hit.Revision {
		return nil, "", ErrConflict
	}
	if strings.TrimSpace(note.AnchorJSON) != "" {
		var anchor models.NoteAnchor
		if json.Unmarshal([]byte(note.AnchorJSON), &anchor) != nil {
			return nil, "", ErrConflict
		}
		capturedSnapshot = anchor.SnapshotID
	}
	raw := note.CitationsJSON
	if hit.Kind == "owner_reflection" {
		raw = note.ReferencesJSON
	}
	if err = json.Unmarshal([]byte(raw), &refs); err != nil {
		return nil, "", err
	}
	return refs, capturedSnapshot, nil
}

func (s *Store) questionStudyKeypointReferences(ctx context.Context, hit KnowledgeSearchHit) ([]string, error) {
	var refs []string
	point, err := s.GetKeyPoint(ctx, hit.ObjectID)
	if err != nil {
		return nil, err
	}
	if point.StaleAt != "" || point.EvidenceStatus == "stale" || point.ProductionStatus == models.KeyPointDismissed || (point.QualityStatus != models.KeyPointReady && point.QualityStatus != models.KeyPointOwnerConfirmed) {
		return nil, ErrConflict
	}
	if err = json.Unmarshal([]byte(point.CitationsJSON), &refs); err != nil {
		return nil, err
	}
	return refs, nil
}

func (s *Store) freezeQuestionStudyMaterialSegments(ctx context.Context, hit KnowledgeSearchHit, material *provider.QuestionStudyMaterial, refs []string, capturedSnapshot string) error {
	var snapshot *models.SourceSnapshot
	var err error
	if capturedSnapshot != "" {
		snapshot, err = s.GetSourceSnapshot(ctx, capturedSnapshot)
	} else {
		snapshot, err = s.FreezeSourceSnapshot(ctx, models.SourceType(hit.SourceType), hit.SourceID)
	}
	if err != nil {
		return err
	}
	if snapshot.SourceType != models.SourceType(hit.SourceType) || snapshot.SourceID != hit.SourceID {
		return ErrConflict
	}
	_, audio, docs, err := s.SnapshotContent(ctx, snapshot.ID)
	if err != nil {
		return err
	}
	segments := map[string]provider.KnowledgeEvidenceSegment{}
	for _, seg := range audio {
		segments[seg.ID] = provider.KnowledgeEvidenceSegment{SegmentID: seg.ID, Text: seg.Text, Position: seg.Start}
	}
	for _, seg := range docs {
		segments[seg.ID] = provider.KnowledgeEvidenceSegment{SegmentID: seg.ID, Text: seg.Text, Position: float64(seg.Position)}
	}
	for _, id := range refs {
		segment, ok := segments[id]
		if !ok || strings.TrimSpace(id) == "" {
			return ErrConflict
		}
		material.Segments = append(material.Segments, segment)
	}
	material.SnapshotID = snapshot.ID
	if (hit.Kind == "original" || hit.Kind == "document") && (len(material.Segments) != 1 || material.Content != material.Segments[0].Text) {
		return ErrConflict
	}
	return nil
}

func (s *Store) canSendQuestionStudySource(ctx context.Context, source QuestionStudySource, name string) (bool, error) {
	if !validSourceType(models.SourceType(source.SourceType)) {
		return false, ErrInvalidEditorialState
	}
	var live int
	err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM `+sourceTable(models.SourceType(source.SourceType))+` WHERE id=? AND archived_at IS NULL AND NOT EXISTS(SELECT 1 FROM source_snapshots WHERE source_type=? AND source_id=? AND status='purged')`, source.SourceID, source.SourceType, source.SourceID).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return s.CanSendSourceToProvider(ctx, models.SourceType(source.SourceType), source.SourceID, name)
}
