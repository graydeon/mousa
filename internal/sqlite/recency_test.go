package sqlite

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/graydeon/mousa/internal/mousa"
)

var morning = time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)

// noteStore writes notes at chosen times; the store clock also dates queries.
type noteStore struct {
	*Store
	source mousa.SourceID
	now    time.Time
}

func openNoteStore(t *testing.T) *noteStore {
	t.Helper()
	source, err := mousa.NewSourceID("mousa-local", "activation-test")
	if err != nil {
		t.Fatal(err)
	}
	s := &noteStore{Store: openLexicalStore(t), source: source}
	t.Cleanup(func() { s.Close() })
	s.clock = func() time.Time { return s.now }
	return s
}

func (s *noteStore) write(t *testing.T, at time.Time, path, text string, supersedes ...mousa.SHA256) mousa.SHA256 {
	t.Helper()
	s.now = at
	note, err := s.Remember(t.Context(), s.source, "writer", []byte(text), nil, supersedes, func(scoped *Store, item string, _ int64) error {
		_, repr, normalized := prepareLocalRevision(t, scoped, item, text, mousa.TextSegmentNoteV1)
		_, err := scoped.ActivateLocalItem(t.Context(), s.source, item, repr.ID, normalized, &path, "")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return note.ID
}

func (s *noteStore) search(t *testing.T, limit int, texts ...string) []mousa.Passage {
	t.Helper()
	request := auditRequest(s.source)
	request.Texts, request.Limit = texts, limit
	result, err := s.Query(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Query(t.Context(), request)
	if err != nil || !reflect.DeepEqual(result, again) {
		t.Fatalf("repeated query differs: %v\n%+v\n%+v", err, result, again)
	}
	return result.Passages
}

// fill adds notes on unrelated topics that all use the word deployed.
func (s *noteStore) fill(t *testing.T, count int) {
	t.Helper()
	for i := range count {
		s.write(t, morning.Add(-time.Duration(i+1)*time.Hour), "work/filler", fmt.Sprintf("service%d was deployed to host%d", i, i))
	}
}

func TestSameDayConflictPutsNewerNoteFirst(t *testing.T) {
	for _, texts := range [][]string{{"tidewatch deployed"}, {"tidewatch deployed", "is tidewatch deployed"}} {
		s := openNoteStore(t)
		s.fill(t, 8)
		stale := s.write(t, morning, "work/plans", "tidewatch is built, nothing deployed")
		live := s.write(t, morning.Add(6*time.Hour), "infra/services", "tidewatch is live and reads the example gauges every night, with a chart by noon")

		got := s.search(t, 10, texts...)
		if len(got) != 10 || got[0].Note.ID != live || got[1].Note.ID != stale {
			t.Fatalf("%q: newer note is not first: %+v", texts, got)
		}
		if !slices.Equal(got[0].Conflicts, []mousa.SHA256{stale}) || !slices.Equal(got[1].Conflicts, []mousa.SHA256{live}) {
			t.Fatalf("conflicts = %v and %v", got[0].Conflicts, got[1].Conflicts)
		}
		for i, passage := range got {
			if i > 1 && passage.Conflicts != nil {
				t.Fatalf("a common word joined a conflict: %+v", passage)
			}
			if passage.Score == nil || passage.Score.Lexical <= 0 || i > 0 && passage.Score.Final > got[i-1].Score.Final {
				t.Fatalf("passage %d score = %+v", i, passage.Score)
			}
		}
		// The newer note takes the place even when only one passage fits.
		if one := s.search(t, 1, texts...); len(one) != 1 || one[0].Note.ID != live || one[0].Conflicts != nil {
			t.Fatalf("limit 1 = %+v", one)
		}

		merged := s.write(t, morning.Add(7*time.Hour), "infra/services", "tidewatch is deployed", stale, live)
		got = s.search(t, 10, texts...)
		if got[0].Note.ID != merged {
			t.Fatalf("merged note is not first: %+v", got[0])
		}
		for _, passage := range got {
			if passage.Conflicts != nil || passage.Note.ID == stale || passage.Note.ID == live {
				t.Fatalf("superseded note or conflict remains: %+v", passage)
			}
		}
		request := auditRequest(s.source)
		request.Texts, request.IncludeSuperseded = texts, true
		result, err := s.Query(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		for _, passage := range result.Passages {
			if passage.Conflicts != nil {
				t.Fatalf("reconciled notes conflict: %+v", passage)
			}
		}
	}
}

func TestRecencyIsBounded(t *testing.T) {
	s := openNoteStore(t)
	s.fill(t, 8)
	old := s.write(t, morning.AddDate(-5, 0, 0), "work/old", "harbor crane inspection schedule")
	s.write(t, morning, "work/new", "the crane is painted blue")
	if got := s.search(t, 10, "harbor crane inspection"); len(got) != 2 || got[0].Note.ID != old || got[0].Conflicts != nil {
		t.Fatalf("a newer weak match beat a clearly better one: %+v", got)
	}

	// Equal text statistics: the newer note wins although the older one is first in the index.
	s = openNoteStore(t)
	for i := range 5 {
		s.write(t, morning.AddDate(-1, 0, i), "work/log", fmt.Sprintf("walrus census entry%d", i))
	}
	fresh := s.write(t, morning, "work/log", "walrus census entry9")
	got := s.search(t, 1, "walrus")
	if len(got) != 1 || got[0].Note.ID != fresh {
		t.Fatalf("recency did not lift a note from outside the limit: %+v", got)
	}
	if score := got[0].Score; score.Recency != 1 || score.Final != score.Lexical {
		t.Fatalf("fresh note score = %+v", score)
	}
	s.now = morning.Add(recencyHalfLife)
	if got := s.search(t, 1, "walrus")[0].Score; got.Recency < 0.899999 || got.Recency > 0.900001 {
		t.Fatalf("recency after one half-life = %v, want 0.9", got.Recency)
	}
}

func TestDocumentsKeepTheirLexicalScore(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	s.clock = func() time.Time { return time.Now().AddDate(10, 0, 0) }
	source, _ := seedAuditItem(t, s, "a", "harbor plan")
	seedAuditItem(t, s, "b", "harbor plan changed")
	result, err := s.Query(t.Context(), auditRequest(source))
	if err != nil || len(result.Passages) != 2 {
		t.Fatalf("query = %+v, %v", result, err)
	}
	for _, passage := range result.Passages {
		if passage.Score.Recency != 1 || passage.Score.Final != passage.Score.Lexical || passage.Conflicts != nil {
			t.Fatalf("document score = %+v, conflicts %v", passage.Score, passage.Conflicts)
		}
	}
}
