package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/woyin/orangecast/internal/models"
	"github.com/woyin/orangecast/internal/provider"
)

// ConfirmedSpeaker summarizes the sources with an Owner-confirmed mapping.
type ConfirmedSpeaker struct {
	Name        string
	SourceCount int
	UpdatedAt   string
}

// SpeakerTimelineSegment is a passage from the exact transcript version the Owner mapped.
type SpeakerTimelineSegment struct {
	SourceType                                         models.SourceType
	SourceID, SourceTitle, SegmentID, SourceDate, Text string
	TranscriptVersion                                  int
	StartSeconds                                       float64
}

// ListConfirmedSpeakers groups confirmed names across distinct sources.
func (s *Store) ListConfirmedSpeakers(ctx context.Context) ([]ConfirmedSpeaker, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT confirmed_name, COUNT(*), MAX(updated_at) FROM (
 SELECT confirmed_name, source_type, source_id, MAX(updated_at) AS updated_at FROM speaker_mappings
 WHERE confirmed_name <> '' GROUP BY confirmed_name, source_type, source_id
 ) GROUP BY confirmed_name ORDER BY confirmed_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var speakers []ConfirmedSpeaker
	for rows.Next() {
		var speaker ConfirmedSpeaker
		if err := rows.Scan(&speaker.Name, &speaker.SourceCount, &speaker.UpdatedAt); err != nil {
			return nil, err
		}
		speakers = append(speakers, speaker)
	}
	return speakers, rows.Err()
}

// SpeakerTimeline returns matched passages in source date and playback order.
func (s *Store) SpeakerTimeline(ctx context.Context, speakerName string) ([]SpeakerTimelineSegment, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT m.source_type, m.source_id, src.title, src.source_date,
 m.transcript_version, m.speaker_label, seg.value ->> '$.speaker',
 seg.value ->> '$.id', seg.value ->> '$.start', seg.value ->> '$.text'
 FROM speaker_mappings m
 JOIN (SELECT 'episode' AS source_type, id, title, COALESCE(NULLIF(published_at,''), created_at) AS source_date FROM episodes
 UNION ALL SELECT 'upload', id, original_filename, created_at FROM uploads) src
 ON src.source_type=m.source_type AND src.id=m.source_id
 JOIN artifact_versions a ON a.source_type=m.source_type AND a.source_id=m.source_id AND a.version=m.transcript_version AND a.kind='transcript'
 JOIN json_each(a.payload, '$.segments') seg ON seg.value ->> '$.speaker' IS NOT NULL
 WHERE m.confirmed_name=? AND m.confirmed_name<>''
 ORDER BY julianday(src.source_date), m.source_type, m.source_id, CAST(seg.value ->> '$.start' AS REAL), m.transcript_version, seg.key`, speakerName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var timeline []SpeakerTimelineSegment
	for rows.Next() {
		var seg SpeakerTimelineSegment
		var label, segmentSpeaker string
		if err := rows.Scan(&seg.SourceType, &seg.SourceID, &seg.SourceTitle, &seg.SourceDate, &seg.TranscriptVersion, &label, &segmentSpeaker, &seg.SegmentID, &seg.StartSeconds, &seg.Text); err != nil {
			return nil, err
		}
		if strings.TrimSpace(segmentSpeaker) == label {
			timeline = append(timeline, seg)
		}
	}
	return timeline, rows.Err()
}

// SourceClaim is a linked passage or material with its recorded stance and source locator.
type SourceClaim struct {
	Kind, ObjectID, Title, Content, Role, Href, CreatedAt string
	StartSeconds                                          *float64
}

// QuestionComparison holds confirmed materials and the Owner's reflections on a learning question.
type QuestionComparison struct {
	Question                                                  *LearningQuestion
	Support, Complement, Opposition, Unclassified, OwnerNotes []SourceClaim
}

// QuestionClaimComparison compares linked materials using previously recorded selection roles.
func (s *Store) QuestionClaimComparison(ctx context.Context, questionID string) (*QuestionComparison, error) {
	q, err := s.GetLearningQuestion(ctx, questionID)
	if err != nil {
		return nil, err
	}
	relations, err := s.ListLearningQuestionRelations(ctx, questionID)
	if err != nil {
		return nil, err
	}
	roles, err := s.questionComparisonRoles(ctx, questionID, relations)
	if err != nil {
		return nil, err
	}
	result := &QuestionComparison{Question: q}
	for _, link := range relations {
		if link.State != "confirmed" {
			continue
		}
		claim, version, reflection, err := s.questionComparisonMaterial(ctx, link)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if reflection {
			result.OwnerNotes = append(result.OwnerNotes, claim)
			continue
		}
		claim.Role = roles[comparisonMaterialKey{link.Kind, link.ObjectID, version}]
		switch claim.Role {
		case "support":
			result.Support = append(result.Support, claim)
		case "complement":
			result.Complement = append(result.Complement, claim)
		case "opposition":
			result.Opposition = append(result.Opposition, claim)
		default:
			result.Unclassified = append(result.Unclassified, claim)
		}
	}
	sort.SliceStable(result.OwnerNotes, func(i, j int) bool { return result.OwnerNotes[i].CreatedAt < result.OwnerNotes[j].CreatedAt })
	return result, nil
}

type comparisonMaterialKey struct {
	kind, id string
	version  int
}

func (s *Store) questionComparisonRoles(ctx context.Context, questionID string, links []LearningQuestionRelation) (map[comparisonMaterialKey]string, error) {
	roles := make(map[comparisonMaterialKey]string)
	for _, link := range links {
		if link.Kind != "article" || link.State != "confirmed" {
			continue
		}
		article, err := s.GetKnowledgeArticle(ctx, link.ObjectID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var request provider.KnowledgeArticleRequest
		if err := json.Unmarshal([]byte(article.InputJSON), &request); err != nil {
			return nil, err
		}
		if request.Question == nil || request.Question.ID != questionID {
			continue
		}
		var topic provider.KnowledgeTopic
		if err := json.Unmarshal([]byte(article.TopicJSON), &topic); err != nil {
			return nil, err
		}
		materials := make(map[string]comparisonMaterialKey, len(request.Materials))
		for _, material := range request.Materials {
			kind := material.Kind
			if kind == "source_note" || kind == "owner_reflection" {
				kind = "note"
			}
			materials[material.ID] = comparisonMaterialKey{kind, material.ID, material.Version}
		}
		for _, selection := range topic.Selection {
			key, ok := materials[selection.MaterialID]
			// Discovery records omitted candidates with a synthetic complement role.
			if !ok || key.version < 1 || (!selection.Selected && selection.Reason == "模型未采用此候选，未提供进一步判断（程序记录）") {
				continue
			}
			switch selection.Role {
			case "support", "complement", "opposition":
				if previous, exists := roles[key]; exists && previous != selection.Role {
					roles[key] = ""
				} else {
					roles[key] = selection.Role
				}
			}
		}
	}
	return roles, nil
}

func (s *Store) questionComparisonMaterial(ctx context.Context, link LearningQuestionRelation) (SourceClaim, int, bool, error) {
	claim := SourceClaim{Kind: link.Kind, ObjectID: link.ObjectID, CreatedAt: link.CreatedAt}
	sourceType := models.SourceType(link.SourceType)
	version := link.Version
	reflection := false
	switch link.Kind {
	case "source":
		claim.Title = s.SourceTitle(ctx, sourceType, link.SourceID)
		claim.Href = comparisonSourceHref(sourceType, link.SourceID, nil)
	case "keypoint":
		point, err := s.GetKeyPoint(ctx, link.ObjectID)
		if err != nil {
			return claim, 0, false, err
		}
		version = point.CardVersion
		claim.Title, claim.Content, claim.StartSeconds = point.SourceTitle, point.Content, &point.TimeStart
		claim.Href = comparisonSourceHref(point.SourceType, point.SourceID, claim.StartSeconds)
	case "evidence":
		snapshot, err := s.GetSourceSnapshot(ctx, link.ObjectID)
		if err != nil {
			return claim, 0, false, err
		}
		if snapshot.Status == models.SnapshotPurged {
			return claim, 0, false, ErrNotFound
		}
		claim.Title, claim.Href = snapshot.Title, "/evidence/"+url.PathEscape(snapshot.ID)
	case "note":
		note, err := s.GetOwnerNote(ctx, link.ObjectID)
		if err != nil {
			return claim, 0, false, err
		}
		version, reflection = note.Revision, note.Kind == "owner_reflection"
		claim.Title, claim.Content, claim.CreatedAt = s.SourceTitle(ctx, models.SourceType(note.SourceType), note.SourceID), note.Content, note.CreatedAt
		claim.Href = "/notes/" + url.PathEscape(note.ID) + "/history"
		if note.AnchorJSON != "" {
			var anchor struct {
				NoPosition bool     `json:"no_position"`
				Position   *float64 `json:"position"`
			}
			if err := json.Unmarshal([]byte(note.AnchorJSON), &anchor); err != nil {
				return claim, 0, false, err
			}
			if !anchor.NoPosition {
				claim.StartSeconds = anchor.Position
			}
		}
	default:
		return claim, 0, false, ErrNotFound
	}
	return claim, version, reflection, nil
}

func comparisonSourceHref(kind models.SourceType, id string, position *float64) string {
	id = url.PathEscape(id)
	if kind == models.SourceDocument {
		if position == nil {
			return "/documents/" + id
		}
		return fmt.Sprintf("/documents/%s#%s-p%04d", id, id, int(*position))
	}
	href := "/sources/" + url.PathEscape(string(kind)) + "/" + id
	if position != nil {
		href += fmt.Sprintf("?t=%.3f", *position)
	}
	return href
}
