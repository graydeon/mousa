package sqlite

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

func auditRequest(source mousa.SourceID) mousa.QueryRequest {
	return mousa.QueryRequest{
		Scope: mousa.Scope{Source: source}, Texts: []string{"harbor"},
		Budget: mousa.Budget{Limit: 8192, Unit: mousa.BudgetBytes},
	}
}

func seedAuditItem(t *testing.T, s *Store, name, text string) (mousa.SourceID, mousa.Segment) {
	t.Helper()
	return seedAuditItemAtPath(t, s, name, nil, text)
}

func seedAuditItemAtPath(t *testing.T, s *Store, name string, path *string, text string) (mousa.SourceID, mousa.Segment) {
	t.Helper()
	source, repr, normalized := prepareLocalRevision(t, s, name, text)
	segments, err := mousa.SegmentUTF8Text(repr, normalized)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActivateLocalItem(t.Context(), source.ID, name, repr.ID, normalized, path, ""); err != nil {
		t.Fatal(err)
	}
	return source.ID, segments[0]
}

func TestQueryFaultyProposalsDoNotReleaseEvidence(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, good := seedAuditItem(t, s, "allowed", "harbor allowed evidence")
	_, sameSource := seedAuditItem(t, s, "wrong-digest", "harbor evidence for rejection")
	if _, _, err := s.SetSourceAccess(ctx, a, mousa.SourceAccessAllow, "test"); err != nil {
		t.Fatal(err)
	}
	b := testSourceNamed(t, "denied")
	if err := s.PutSource(ctx, b); err != nil {
		t.Fatal(err)
	}
	oid, err := mousa.NewObservationID(b.ID, "test observation")
	if err != nil {
		t.Fatal(err)
	}
	obs := mousa.Observation{ID: oid, Schema: mousa.ObservationSchema, SourceID: b.ID, ExternalObservationID: "test observation"}
	if err := s.PutObservation(ctx, obs); err != nil {
		t.Fatal(err)
	}
	denied := addEnforcedDocument(t, s, obs, "one", "harbor denied evidence").segments[0]
	if _, _, err := s.SetSourceAccess(ctx, b.ID, mousa.SourceAccessDeny, "test"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		fault proposal
	}{
		{"denied", proposal{SegmentID: denied.ID, ContentSHA256: denied.ContentSHA256, Score: -4}},
		{"stale digest", proposal{SegmentID: sameSource.ID, ContentSHA256: good.ContentSHA256, Score: -4}},
		{"unknown", proposal{SegmentID: mousa.SegmentID{1}, ContentSHA256: good.ContentSHA256, Score: -4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s.propose = func(_ context.Context, _ queryer, _ []string, sources []mousa.SourceID, _ int) ([]proposal, *mousa.BM25Stats, error) {
				if !slices.Equal(sources, []mousa.SourceID{a}) {
					t.Fatalf("proposer got %v, want only %v", sources, a)
				}
				return []proposal{tt.fault, {SegmentID: good.ID, ContentSHA256: good.ContentSHA256, Score: -2}}, nil, nil
			}
			result, err := s.Query(t.Context(), auditRequest(a))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Passages) != 1 || result.Passages[0].SegmentID != good.ID ||
				result.Passages[0].Rank != 1 || result.Passages[0].Text != "harbor allowed evidence" {
				t.Fatalf("verified passages changed: %+v", result.Passages)
			}
		})
	}
}

func TestQueryIsAnAtomicRead(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, _ := seedAuditItem(t, s, "allowed", "harbor evidence")
	allowSource(t, s, a)
	if _, err := s.db.ExecContext(ctx, `CREATE TEMP TRIGGER refuse_query_write BEFORE INSERT ON log
		BEGIN SELECT RAISE(ABORT, 'injected query write'); END`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM log`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	result, err := s.Query(ctx, auditRequest(a))
	if err != nil || len(result.Passages) != 1 {
		t.Fatalf("query = %+v, %v; want one passage", result, err)
	}
	var after int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM log`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("query wrote log rows: before %d, after %d", before, after)
	}
}

func TestQueryResultSurvivesReopen(t *testing.T) {
	ctx := t.Context()
	s := openLexicalStore(t)
	a, segment := seedAuditItem(t, s, "allowed", "harbor prepared evidence")
	if _, _, err := s.SetSourceAccess(ctx, a, mousa.SourceAccessAllow, "test"); err != nil {
		t.Fatal(err)
	}
	first, err := s.Query(ctx, auditRequest(a))
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Query(ctx, auditRequest(a))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Passages) != 1 || first.Passages[0].SegmentID != segment.ID {
		t.Fatalf("query lost the seeded passage: %+v", first.Passages)
	}
	if !reflect.DeepEqual(first.Passages, second.Passages) {
		t.Fatalf("repeated query changed the passages: %+v vs %+v", first, second)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	again, err := reopened.Query(ctx, auditRequest(a))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first.Passages, again.Passages) {
		t.Fatalf("reopen changed the passages: %+v vs %+v", first, again)
	}
}

func TestQueryLimitAppliesAfterSourceScope(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, weak := seedAuditItem(t, s, "allowed", "harbor with many unrelated words in the passage")
	allowSource(t, s, a)
	b := testPushBatch(t, "peer", nil)
	if err := s.ApplyIngest(ctx, b); err != nil {
		t.Fatal(err)
	}
	strong := addEnforcedDocument(t, s, b.Observation, "peer", "harbor harbor").segments[0]
	global, err := s.SearchLexical(ctx, "harbor", 1)
	if err != nil || len(global) != 1 || global[0].Segment.ID != strong.ID {
		t.Fatalf("fixture did not make the denied result outrank the allowed one: %+v, %v", global, err)
	}
	req := auditRequest(a)
	req.Limit = 1
	result, err := s.Query(ctx, req)
	if err != nil || len(result.Passages) != 1 || result.Passages[0].SegmentID != weak.ID {
		t.Fatalf("limit let a source outside the scope crowd out evidence: %+v, %v", result, err)
	}
}

func TestCollectionOmitsMetaPath(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, meta := seedAuditItem(t, s, "layout", "harbor harbor")
	_, regular := seedAuditItem(t, s, "normal", "harbor with many unrelated words in the passage")
	allowSource(t, s, a)
	moved, err := s.SetDocumentPath(ctx, a, "layout", "_guide/index", "test")
	if err != nil || !moved {
		t.Fatalf("move layout to meta path: moved=%t err=%v", moved, err)
	}
	moved, err = s.SetDocumentPath(ctx, a, "normal", "topics/_guide", "test")
	if err != nil || !moved {
		t.Fatalf("move normal below an underscore segment: moved=%t err=%v", moved, err)
	}
	if err := s.CreateCollection(ctx, "fleet"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCollectionSource(ctx, "fleet", a, true); err != nil {
		t.Fatal(err)
	}
	b := testPushBatch(t, "peer", nil)
	if err := s.ApplyIngest(ctx, b); err != nil {
		t.Fatal(err)
	}
	allowSource(t, s, b.Source.ID)

	req := auditRequest(a)
	sourceResult, err := s.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	collectionReq := req
	collectionReq.Scope = mousa.Scope{Collection: "fleet"}
	collectionResult, err := s.Query(ctx, collectionReq)
	if err != nil {
		t.Fatal(err)
	}
	listReq := req
	listReq.Scope = mousa.Scope{Sources: []mousa.SourceID{a, b.Source.ID}}
	listResult, err := s.Query(ctx, listReq)
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name   string
		result mousa.QueryResult
	}{
		{"source", sourceResult},
		{"list", listResult},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if len(tt.result.Passages) != 2 {
				t.Fatalf("passages = %+v, want two", tt.result.Passages)
			}
			first := tt.result.Passages[0]
			if first.SegmentID != meta.ID || first.Path != "_guide/index" || first.Rank != 1 {
				t.Fatalf("first passage = %+v, want meta at _guide/index rank 1", first)
			}
		})
	}

	if len(collectionResult.Passages) != 1 {
		t.Fatalf("collection passages = %+v, want only the regular passage", collectionResult.Passages)
	}
	released := collectionResult.Passages[0]
	if released.SegmentID != regular.ID || released.Path != "topics/_guide" || released.Rank != 2 {
		t.Fatalf("collection passage = %+v, want regular at topics/_guide rank 2", released)
	}

	limitedReq := collectionReq
	limitedReq.Limit = 1
	limitedResult, err := s.Query(ctx, limitedReq)
	if err != nil {
		t.Fatal(err)
	}
	if len(limitedResult.Passages) != 1 || limitedResult.Passages[0].SegmentID != regular.ID {
		t.Fatalf("limited collection passages = %+v, want the first eligible regular passage", limitedResult.Passages)
	}

	moved, err = s.SetDocumentPath(ctx, a, "layout", "docs/layout", "test")
	if err != nil || !moved {
		t.Fatalf("move layout out of meta path: moved=%t err=%v", moved, err)
	}
	movedResult, err := s.Query(ctx, collectionReq)
	if err != nil {
		t.Fatal(err)
	}
	if len(movedResult.Passages) != 2 || movedResult.Passages[0].SegmentID != meta.ID || movedResult.Passages[0].Path != "docs/layout" {
		t.Fatalf("moved collection passages = %+v, want docs/layout first of two", movedResult.Passages)
	}
	if _, err := s.Verify(ctx); err != nil {
		t.Fatalf("verify after path move: %v", err)
	}
}

func TestVerifyCreationPathProjection(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, _ := seedAuditItem(t, s, "created", "harbor evidence")
	var record []byte
	if err := s.db.QueryRowContext(ctx, `SELECT record_json FROM item_changes WHERE source_id = ?`, a[:]).Scan(&record); err != nil {
		t.Fatal(err)
	}
	creation, err := mousa.DecodeItemChange(record)
	if err != nil {
		t.Fatal(err)
	}
	if creation.Schema != mousa.ItemChangeSchema || creation.CreationPath != "created" {
		t.Fatalf("default creation record schema/path = %q/%q, want current schema and item ID", creation.Schema, creation.CreationPath)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE local_items SET path = 'tampered' WHERE source_id = ? AND item_id = 'created'`, a[:]); err != nil {
		t.Fatal(err)
	}
	_, err = s.VerifyLog(ctx)
	if !IsCode(err, CodeIntegrity) || !strings.Contains(err.Error(), "path") || !strings.Contains(err.Error(), "log") {
		t.Fatalf("VerifyLog error = %v, want integrity path/log contradiction", err)
	}
}

func TestItemPathAtSeq(t *testing.T) {
	anchored := itemPathHistory{createdAt: 1, initial: "_x"}
	if path, known := anchored.pathAtSeq(1); !known || path != "_x" {
		t.Fatalf("anchored path at creation = %q, %t; want _x, true", path, known)
	}
	if path, known := anchored.pathAtSeq(0); !known || path != mousa.DefaultNotePath {
		t.Fatalf("precreation path = %q, %t; want %q, true", path, known, mousa.DefaultNotePath)
	}

	source := mousa.SourceID{1}
	repr := mousa.RepresentationID{2}
	activation, err := mousa.NewItemChange(source, "legacy", 1, nil, &repr, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	histories := pathHistories{}
	if err := histories.applyItemChange(activation); err != nil {
		t.Fatal(err)
	}
	for _, move := range []mousa.PathMove{
		{Actor: "test", Seq: 3, SourceID: source, Records: []mousa.PathMoveEntry{{ItemID: "legacy", OldPath: "_old", NewPath: "middle"}}},
		{Actor: "test", Seq: 5, SourceID: source, Records: []mousa.PathMoveEntry{{ItemID: "legacy", OldPath: "middle", NewPath: "end"}}},
	} {
		if err := histories.applyPathMove(move); err != nil {
			t.Fatal(err)
		}
	}
	history := histories[source]["legacy"]
	for _, tt := range []struct {
		asOf uint64
		want string
	}{
		{2, "_old"},
		{3, "middle"},
		{4, "middle"},
		{5, "end"},
	} {
		if path, known := history.pathAtSeq(tt.asOf); !known || path != tt.want {
			t.Fatalf("legacy path as of %d = %q, %t; want %q, true", tt.asOf, path, known, tt.want)
		}
	}

	unanchoredSource := mousa.SourceID{2}
	unanchoredActivation, err := mousa.NewItemChange(unanchoredSource, "unanchored", 1, nil, &repr, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := histories.applyItemChange(unanchoredActivation); err != nil {
		t.Fatal(err)
	}
	if path, known := histories[unanchoredSource]["unanchored"].pathAtSeq(1); known || path != "" {
		t.Fatalf("unanchored legacy path = %q, %t; want empty, false", path, known)
	}
}

// A query's read snapshot runs on the query-only pool, so it finishes while
// another request holds the single write connection.
func TestQuerySnapshotDoesNotWaitForWriter(t *testing.T) {
	ctx := t.Context()
	s := openLexicalStore(t)
	defer s.Close()
	a, _ := seedAuditItem(t, s, "allowed", "harbor parallel evidence")
	if _, _, err := s.SetSourceAccess(ctx, a, mousa.SourceAccessAllow, "test"); err != nil {
		t.Fatal(err)
	}
	writer, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(300 * time.Millisecond)
		writer.Close()
		close(released)
	}()
	start := time.Now()
	if _, err := s.Query(ctx, auditRequest(a)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-released:
		if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
			t.Fatalf("snapshot waited for the writer: %v", elapsed)
		}
	default:
	}
}
