package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/woyin/orangecast/internal/models"
)

// TestDomainInvariants_SingleOwnerNoMultiTenantColumns enforces the single-owner
// product boundary (ADR-0003 / ADR-0007): no SQLite table may introduce tenant,
// organization, or multi-member ownership columns.
func TestDomainInvariants_SingleOwnerNoMultiTenantColumns(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	rows, err := s.DB.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if len(tables) == 0 {
		t.Fatal("expected migrated tables in SQLite schema")
	}

	forbiddenCols := map[string]bool{
		"tenant_id": true,
		"org_id":    true,
		"member_id": true,
	}
	for _, tbl := range tables {
		colRows, err := s.DB.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%q)`, tbl))
		if err != nil {
			t.Fatalf("pragma table_info(%s): %v", tbl, err)
		}
		for colRows.Next() {
			var cid int
			var name, ctype string
			var notnull, pk int
			var dflt any
			if err := colRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				t.Fatalf("scan pragma(%s): %v", tbl, err)
			}
			if forbiddenCols[strings.ToLower(name)] {
				t.Errorf("table %s violates single-owner boundary with column %s", tbl, name)
			}
		}
		colRows.Close()
	}
}

// TestDomainInvariants_RelationKindDefaults enforces ADR-0018: CitedDerivative
// tables default relation_kind to 'citation' while GeneratedDerivative tables
// default relation_kind to 'reference'.
func TestDomainInvariants_RelationKindDefaults(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()

	wantDefaults := map[string]string{
		"keypoint_index": "'citation'",
		"annotations":    "'citation'",
		"pins":           "'citation'",
		"paraphrases":    "'reference'",
		"study_messages": "'reference'",
	}
	for tbl, want := range wantDefaults {
		rows, err := s.DB.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%q)`, tbl))
		if err != nil {
			t.Fatalf("pragma table_info(%s): %v", tbl, err)
		}
		found := false
		for rows.Next() {
			var cid, notnull, pk int
			var name, ctype string
			var dflt *string
			if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				t.Fatalf("scan pragma(%s): %v", tbl, err)
			}
			if name == "relation_kind" {
				found = true
				got := ""
				if dflt != nil {
					got = *dflt
				}
				if got != want {
					t.Errorf("table %s.relation_kind default = %q, want %q", tbl, got, want)
				}
			}
		}
		rows.Close()
		if !found {
			t.Errorf("table %s missing required relation_kind column", tbl)
		}
	}
}

// TestDomainInvariants_UnconfirmedSpeakersNeverLeak enforces that only
// Owner-confirmed speakers appear in cross-episode speaker aggregations.
func TestDomainInvariants_UnconfirmedSpeakersNeverLeak(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	epID := seedSnapshotEpisode(t, s)
	ver := seedSnapshotTranscript(t, s, models.SourceEpisode, epID, "inv")

	if _, err := s.DB.ExecContext(ctx,
		"INSERT INTO speaker_mappings(source_type, source_id, transcript_version, speaker_label, confirmed_name) VALUES(?,?,?,?,?)",
		string(models.SourceEpisode), epID, ver, "Speaker A", "Confirmed Guest",
	); err != nil {
		t.Fatalf("insert confirmed speaker: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		"INSERT INTO speaker_mappings(source_type, source_id, transcript_version, speaker_label, confirmed_name) VALUES(?,?,?,?,'')",
		string(models.SourceEpisode), epID, ver, "Speaker B",
	); err != nil {
		t.Fatalf("insert blank unconfirmed speaker: %v", err)
	}

	speakers, err := s.ListConfirmedSpeakers(ctx)
	if err != nil {
		t.Fatalf("ListConfirmedSpeakers: %v", err)
	}
	if len(speakers) != 1 || speakers[0].Name != "Confirmed Guest" {
		t.Fatalf("expected only Confirmed Guest, got %+v", speakers)
	}
	timeline, err := s.SpeakerTimeline(ctx, "Guessed Guest")
	if err != nil {
		t.Fatalf("SpeakerTimeline: %v", err)
	}
	if len(timeline) != 0 {
		t.Fatalf("unconfirmed speaker leaked into SpeakerTimeline: got %d rows", len(timeline))
	}
}
