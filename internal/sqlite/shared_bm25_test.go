package sqlite

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
)

type sharedDoc struct{ key, text string }

func sharedRequest(sources []mousa.SourceID, limit int, texts ...string) mousa.QueryRequest {
	return mousa.QueryRequest{
		Scope:  mousa.Scope{Sources: sources},
		Texts:  texts,
		Budget: mousa.Budget{Limit: 8192, Unit: mousa.BudgetBytes},
		Limit:  limit,
	}
}

// seedSharedPeer pushes one source holding docs in the given order and allows
// it at a fixed access time. Segments come back keyed by document key.
func seedSharedPeer(t *testing.T, s *Store, name string, now int64, docs ...sharedDoc) (mousa.SourceID, mousa.Observation, map[string]mousa.Segment) {
	t.Helper()
	ctx := t.Context()
	source := testSourceNamed(t, name)
	observationID, err := mousa.NewObservationID(source.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	batch := mousa.IngestBatch{AdapterID: "test.adapter", AdapterVersion: "1", Initiative: mousa.InitiativePush, Form: mousa.FormItem, CapturedAtUsec: 1, Source: source, Observation: mousa.Observation{Schema: mousa.ObservationSchema, ID: observationID, SourceID: source.ID, ExternalObservationID: name}}
	if err := s.ApplyIngest(ctx, batch); err != nil {
		t.Fatal(err)
	}
	segments := make(map[string]mousa.Segment, len(docs))
	for _, doc := range docs {
		segments[doc.key] = addEnforcedDocument(t, s, batch.Observation, doc.key, doc.text).segments[0]
	}
	if _, _, err := s.setSourceAccess(ctx, source.ID, mousa.SourceAccessAllow, "test", false, now); err != nil {
		t.Fatal(err)
	}
	return source.ID, batch.Observation, segments
}

func allowAt(t *testing.T, s *Store, source mousa.SourceID, now int64) {
	t.Helper()
	if _, _, err := s.setSourceAccess(t.Context(), source, mousa.SourceAccessAllow, "test", false, now); err != nil {
		t.Fatal(err)
	}
}

// TestSharedBM25ShortNote: the note's single-document shard gives every query
// term the 1e-6 IDF floor, so the raw local-score merge prefers the peer's
// long document where "harbor" is rare. Shared statistics make "buoy" rare
// across the corpus and the short note wins on both rarity and length.
func TestSharedBM25ShortNote(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, note := seedAuditItem(t, s, "notice", "harbor buoy")
	allowAt(t, s, a, 100)
	b, _, _ := seedSharedPeer(t, s, "peer-corpus", 200,
		sharedDoc{"ledger", strings.Repeat("harbor docks ", 200)},
		sharedDoc{"memo", "quarterly filing index"},
		sharedDoc{"summary", "annual review checklist"},
	)
	result, err := s.Query(ctx, sharedRequest([]mousa.SourceID{a, b}, 1, "harbor buoy"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) != 1 || result.Passages[0].SegmentID != note.ID {
		t.Fatalf("passages = %+v, want only the short note", result.Passages)
	}
}

// TestSharedBM25FullMatch: three shards each offer a single-term hit whose
// local IDF beats the one-document shard's floored full match; shared
// statistics must rank the document matching every term first.
func TestSharedBM25FullMatch(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, full := seedAuditItem(t, s, "notice", "coral kelp reef")
	allowAt(t, s, a, 100)
	b, _, _ := seedSharedPeer(t, s, "peer-b", 200,
		sharedDoc{"coral", "coral sandbar"}, sharedDoc{"tide", "tide chart"}, sharedDoc{"moon", "moon phase"})
	c, _, _ := seedSharedPeer(t, s, "peer-c", 300,
		sharedDoc{"kelp", "kelp forest"}, sharedDoc{"wave", "wave gauge"}, sharedDoc{"wind", "wind rose"})
	d, _, _ := seedSharedPeer(t, s, "peer-d", 400,
		sharedDoc{"reef", "reef crest"}, sharedDoc{"depth", "depth sounder"}, sharedDoc{"current", "current table"})
	result, err := s.Query(ctx, sharedRequest([]mousa.SourceID{a, b, c, d}, 4, "coral kelp reef"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) != 4 || result.Passages[0].SegmentID != full.ID {
		t.Fatalf("passages = %+v, want the full match first of four", result.Passages)
	}
}

// TestSharedBM25FTS5Parity scores one shard through the shared path and
// compares it with the shard's own FTS5 bm25() order and score bits.
func TestSharedBM25FTS5Parity(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	items := []sharedDoc{
		{"note-a", "été—été—été harbor"}, // overlapping two-token phrase after folding
		{"note-b", "reef reef reef kelp"},
		{"note-c", "coral reef buoy"},
		{"note-d", "harbor docks work"},
		{"note-e", "été reef"}, // single "ete": phrase frequency zero, DF nonzero
	}
	var a mousa.SourceID
	for _, item := range items {
		a, _ = seedAuditItem(t, s, item.key, item.text)
	}
	allowAt(t, s, a, 100)
	scopes, err := lexicalScopes(ctx, s.db, []mousa.SourceID{a})
	if err != nil || len(scopes) != 1 {
		t.Fatalf("lexical scopes = %v, %v; want one shard", scopes, err)
	}
	// Phrase slots: "ete ete", "reef", "reef", zero tokens, "harbor".
	quoted, err := mousa.PrepareLexicalTerms("été—été reef reef — harbor", false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := scopedProposals(ctx, s.db, scopes[0], strings.Join(quoted, " OR "), 50, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	shared, stats, err := sharedProposals(ctx, s.db, scopes, quoted, 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 5 || len(shared) != len(raw) {
		t.Fatalf("raw %d vs shared %d proposals", len(raw), len(shared))
	}
	if stats.Documents != 5 || stats.Tokens != 16 || !slices.Equal(stats.Frequencies, []uint64{1, 3, 3, 0, 2}) {
		t.Fatalf("shared stats = %+v, want 5 documents, 16 tokens and frequencies [1 3 3 0 2]", stats)
	}
	overlap := false
	for _, p := range shared {
		if len(p.Match.Frequencies) == 5 && p.Match.Frequencies[0] == 2 {
			overlap = true // "ete ete" occurs twice inside three consecutive tokens
		}
	}
	if !overlap {
		t.Fatalf("no proposal counted the overlapping phrase twice: %+v", shared)
	}
	ordered := slices.Clone(raw)
	slices.SortFunc(ordered, func(x, y proposal) int {
		return cmp.Or(cmp.Compare(x.Score, y.Score), bytes.Compare(x.SegmentID[:], y.SegmentID[:]))
	})
	for i := range ordered {
		if ordered[i].SegmentID != shared[i].SegmentID {
			t.Fatalf("shared order[%d] = %x, want FTS5 order %x", i, shared[i].SegmentID, ordered[i].SegmentID)
		}
		want, got := ordered[i].Score, shared[i].Score
		if math.Abs(got-want) > 1e-9*max(1, math.Abs(want)) {
			t.Fatalf("shared score[%d] = %.17g, want FTS5 score %.17g within tolerance", i, got, want)
		}
	}
}

func TestSharedBM25Deterministic(t *testing.T) {
	ctx := t.Context()
	seed := func(t *testing.T) (*Store, []mousa.SourceID) {
		s := openLexicalStore(t)
		a, _ := seedAuditItem(t, s, "notice", "harbor buoy")
		allowAt(t, s, a, 100)
		b, _, _ := seedSharedPeer(t, s, "peer-corpus", 200,
			sharedDoc{"ledger", strings.Repeat("harbor docks ", 200)},
			sharedDoc{"memo", "quarterly filing index"})
		return s, []mousa.SourceID{a, b}
	}
	first, sources := seed(t)
	defer first.Close()
	second, sources2 := seed(t)
	defer second.Close()
	one, err := first.Query(ctx, sharedRequest(sources, 2, "harbor buoy"))
	if err != nil {
		t.Fatal(err)
	}
	two, err := second.Query(ctx, sharedRequest(sources2, 2, "harbor buoy"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(one.Passages, two.Passages) {
		t.Fatalf("passages differ across identical stores: %+v vs %+v", one.Passages, two.Passages)
	}

	// Equal shard scores tie at the shard cutoff by segment ID, not rowid:
	// the largest segment ID is dropped even when it was ingested first.
	// Distinct texts keep packing's content dedup out of the tie.
	s := openLexicalStore(t)
	defer s.Close()
	a, segA := seedAuditItem(t, s, "tie-a", "harbor albacore")
	_, segB := seedAuditItem(t, s, "tie-b", "harbor brigantine")
	_, segC := seedAuditItem(t, s, "tie-c", "harbor cutter")
	allowAt(t, s, a, 100)
	b, _, _ := seedSharedPeer(t, s, "peer-corpus", 200, sharedDoc{"ledger", "ledger filing"})
	segments := []mousa.Segment{segA, segB, segC}
	slices.SortFunc(segments, func(x, y mousa.Segment) int { return bytes.Compare(x.ID[:], y.ID[:]) })
	var byRowID []byte
	if err := s.db.QueryRowContext(ctx, `SELECT segment_id FROM segment_lexical_rows
		WHERE segment_id IN (?, ?, ?) ORDER BY rowid DESC LIMIT 1`,
		segA.ID[:], segB.ID[:], segC.ID[:]).Scan(&byRowID); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(byRowID, segments[2].ID[:]) {
		t.Fatalf("tie fixture cannot distinguish cutoffs: largest segment ID %x is last by rowid", segments[2].ID)
	}
	result, err := s.Query(ctx, sharedRequest([]mousa.SourceID{a, b}, 2, "harbor"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) != 2 || result.Passages[0].SegmentID != segments[0].ID ||
		result.Passages[1].SegmentID != segments[1].ID {
		t.Fatalf("cutoff passages = %+v, want the two smallest segment IDs %x %x",
			result.Passages, segments[0].ID, segments[1].ID)
	}
}

// TestSharedBM25CandidateLimit: the candidate limit caps each text's merged
// proposals. An omitted limit uses the default maximum.
func TestSharedBM25CandidateLimit(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	docs := []sharedDoc{}
	for i := range 201 {
		docs = append(docs, sharedDoc{fmt.Sprintf("doc-%03d", i), fmt.Sprintf("harbor memo %d", i)})
	}
	harbor, _, _ := seedSharedPeer(t, s, "harbor-corpus", 100, docs...)
	peer, _, _ := seedSharedPeer(t, s, "peer-sparse", 200, sharedDoc{"sparse", "rareword ledger filing"})
	sources := []mousa.SourceID{harbor, peer}

	omitted, err := s.Query(ctx, sharedRequest(sources, 0, "harbor"))
	if err != nil {
		t.Fatal(err)
	}
	if len(omitted.Passages) != 200 {
		t.Fatalf("omitted passages = %d, want 200", len(omitted.Passages))
	}

	hundred, err := s.Query(ctx, sharedRequest(sources, 100, "harbor"))
	if err != nil {
		t.Fatal(err)
	}
	if len(hundred.Passages) != 100 {
		t.Fatalf("explicit-100 passages = %d, want 100", len(hundred.Passages))
	}

	twoHundred, err := s.Query(ctx, sharedRequest(sources, 200, "harbor"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(twoHundred.Passages, omitted.Passages) {
		t.Fatalf("explicit-200 passages differ from omitted-limit passages: %+v vs %+v", twoHundred.Passages, omitted.Passages)
	}

	if _, err := s.Query(ctx, sharedRequest(sources, 201, "harbor")); !IsCode(err, CodeInvalidQuery) {
		t.Fatalf("limit 201 error = %v, want CodeInvalidQuery", err)
	}

	explicit, err := s.Query(ctx, sharedRequest(sources, 200, "rareword"))
	if err != nil {
		t.Fatal(err)
	}
	sparse, err := s.Query(ctx, sharedRequest(sources, 0, "rareword"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(explicit.Passages, sparse.Passages) || len(sparse.Passages) != 1 {
		t.Fatalf("sparse default passages = %+v, explicit = %+v", sparse.Passages, explicit.Passages)
	}
}

// TestSharedBM25Abstention: a term that occurs in no allowed document is
// reported as a no-match term while packing stays unchanged.
func TestSharedBM25Abstention(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, _ := seedAuditItem(t, s, "notice", "harbor buoy")
	allowAt(t, s, a, 100)
	b, _, _ := seedSharedPeer(t, s, "peer-corpus", 200,
		sharedDoc{"ledger", "harbor docks ledger"}, sharedDoc{"memo", "buoy tender memo"})
	sources := []mousa.SourceID{a, b}
	query := func(texts ...string) mousa.QueryResult {
		t.Helper()
		result, err := s.Query(ctx, sharedRequest(sources, 4, texts...))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, tt := range []struct {
		texts   []string
		missing []string
	}{
		{[]string{"harbor buoy"}, nil},
		{[]string{"harbor zeppelin zeppelin"}, []string{"zeppelin"}},
		{[]string{"zeppelin"}, []string{"zeppelin"}},
		{[]string{"harbor zeppelin", "buoy"}, nil},
		{[]string{"harbor zeppelin", "quasar buoy"}, []string{"zeppelin", "quasar"}},
	} {
		if got := query(tt.texts...).NoMatch; !slices.Equal(got, tt.missing) {
			t.Fatalf("%q no-match = %v, want %v", tt.texts, got, tt.missing)
		}
	}

	flagged := query("harbor zeppelin")
	plain, err := s.Query(ctx, sharedRequest(sources, 4, "harbor"))
	if err != nil {
		t.Fatal(err)
	}
	if len(flagged.Passages) == 0 || len(flagged.Passages) != len(plain.Passages) {
		t.Fatalf("flagged passages = %d, plain = %d; abstention must annotate, not drop", len(flagged.Passages), len(plain.Passages))
	}

	// One allowed source has no shared statistics, so no decision is made.
	single, err := s.Query(ctx, sharedRequest([]mousa.SourceID{b}, 4, "harbor zeppelin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(single.NoMatch) != 0 {
		t.Fatalf("single-source no-match = %v, want none", single.NoMatch)
	}
}

// TestAllTermsFirst: a candidate holding every informative query term ranks
// ahead of a higher-BM25 candidate that repeats one rare term.
func TestAllTermsFirst(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	a, full := seedAuditItem(t, s, "notice", "harbor buoy log with many other words in it today and more")
	allowAt(t, s, a, 100)
	b, _, docs := seedSharedPeer(t, s, "peer-corpus", 200,
		sharedDoc{"loud", "buoy buoy buoy"}, sharedDoc{"memo", "harbor tender memo"},
		sharedDoc{"x", "quarterly filing index"}, sharedDoc{"y", "annual review checklist"})
	sources := []mousa.SourceID{a, b}

	result, err := s.Query(ctx, sharedRequest(sources, 4, "the harbor buoy"))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) < 2 || result.Passages[0].SegmentID != full.ID || result.Passages[1].SegmentID != docs["loud"].ID {
		t.Fatalf("passages = %+v, want the full match first, then the BM25 order", result.Passages)
	}
}
