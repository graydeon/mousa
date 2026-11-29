package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
)

func TestQueryReleasesVerifiedExtracts(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	filler := strings.Repeat("Routine filler sentence about the weather today.\n", 30)
	text := "Port log\n" + filler + "Harbor Status\n" + filler +
		"The harbor crane is offline until Monday.\n" + filler
	source, _ := seedAuditItem(t, s, "port", text)
	allowSource(t, s, source)
	req := auditRequest(source)
	req.Budget.Limit = 1024
	result, err := s.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Trail.Packing.Policy != mousa.PackingExtractV1 {
		t.Fatalf("policy = %q", result.Trail.Packing.Policy)
	}
	var got []string
	for _, p := range result.Passages {
		if !p.Extract || p.ContentSHA256 != mousa.SHA256(sha256.Sum256([]byte(p.Text))) {
			t.Fatalf("passage not a marked extract: %+v", p)
		}
		got = append(got, p.Text)
	}
	// Each matched line brings its nearest preceding heading line.
	if want := "Port log\nHarbor Status\nThe harbor crane is offline until Monday.\n"; strings.Join(got, "") != want {
		t.Fatalf("released %q, want %q", got, want)
	}
	if _, err := s.VerifyTrails(ctx, []mousa.SourceTrailID{result.Trail.ID}); err != nil {
		t.Fatalf("verify extract trail: %v", err)
	}

	// Shift one recorded extract to other bytes of equal length: the pure
	// budget replay still holds, so only the text replay can catch it.
	trail := result.Trail
	trail.Candidates = append([]mousa.Candidate(nil), trail.Candidates...)
	var c *mousa.Candidate
	for i := range trail.Candidates {
		if trail.Candidates[i].Packed == "extract" {
			c = &trail.Candidates[i]
		}
	}
	c.Extracts = append([]mousa.TrailExtract(nil), c.Extracts...)
	e := &c.Extracts[len(c.Extracts)-1]
	shift := e.Range.End - c.Range.Start
	if shift+(e.Range.End-e.Range.Start) > c.Range.End-c.Range.Start {
		shift = 0
	}
	e.Range = mousa.ByteRange{Start: c.Range.Start + shift, End: c.Range.Start + shift + (e.Range.End - e.Range.Start)}
	forged, err := mousa.NewTrail(trail)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeImmediate(ctx, "forge test trail", func(conn *sql.Conn) error { return putTrail(ctx, conn, forged) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyTrails(ctx, []mousa.SourceTrailID{forged.ID}); !IsCode(err, CodeIntegrity) || !strings.Contains(err.Error(), "extract") {
		t.Fatalf("forged extract verify = %v, want integrity extract error", err)
	}
}

func TestQueryKeepsWholeShortItem(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	text := strings.Repeat("The harbor crane is offline until Monday.\n", 10)
	source, _ := seedAuditItem(t, s, "message", text)
	allowSource(t, s, source)
	req := auditRequest(source)
	req.Budget.Limit = 1024 // share 256 < item 420 <= room
	result, err := s.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) != 1 || result.Passages[0].Extract || result.Passages[0].Text != text {
		t.Fatalf("passages = %+v, want the whole item", result.Passages)
	}
	if _, err := s.VerifyTrails(ctx, []mousa.SourceTrailID{result.Trail.ID}); err != nil {
		t.Fatalf("verify whole-item trail: %v", err)
	}
}

func TestVerifyExtractsContinuesPastUnkeptCandidate(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	filler := strings.Repeat("Routine filler sentence about the weather today.\n", 16)
	a, aSegment := seedAuditItem(t, s, "north", "# North\n"+filler+"Harbor crane light is green.\n")
	b, bSegment := seedAuditItem(t, s, "south", "# South\n"+filler+"Harbor crane light is blue.\n")
	for _, source := range []mousa.SourceID{a, b} {
		allowSource(t, s, source)
	}
	req := auditRequest(a)
	req.Scope = mousa.Scope{Source: a}
	if a != b {
		req.Scope = mousa.Scope{Sources: []mousa.SourceID{a, b}}
	}
	req.Budget.Limit = 256
	result, err := s.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	candidates := result.Trail.Candidates
	if len(candidates) != 2 || candidates[0].Packed != "extract" || candidates[1].Packed != "extract" {
		t.Fatalf("expected two extracted candidates: %+v", candidates)
	}

	invalid := result.Trail
	invalid.Candidates = slices.Clone(candidates)
	invalid.Candidates[1].Extracts = slices.Clone(candidates[1].Extracts)
	invalid.Candidates[1].Extracts[0].SHA256[0] ^= 1
	invalid, err = mousa.NewTrail(invalid)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeImmediate(ctx, "seed trail with incorrect extract digest", func(conn *sql.Conn) error {
		return putTrail(ctx, conn, invalid)
	}); err != nil {
		t.Fatal(err)
	}
	name, source := "north", a
	if candidates[0].SegmentID == bSegment.ID {
		name, source = "south", b
	} else if candidates[0].SegmentID != aSegment.ID {
		t.Fatal("first candidate was not a seeded segment")
	}
	if _, err := s.DeleteLocalItem(ctx, source, name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyTrails(ctx, []mousa.SourceTrailID{invalid.ID}); !IsCode(err, CodeIntegrity) {
		t.Fatalf("verify skipped the later indexed extract: %v", err)
	}
	verified, err := s.VerifyTrails(ctx, []mousa.SourceTrailID{result.Trail.ID})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(verified)
	if err != nil || !strings.Contains(string(wire), `"unverifiable_extract_candidates":1`) {
		t.Fatalf("verify should report exactly one unkept candidate: %s, %v", wire, err)
	}
}

func TestQueryReleasesLinelessSegmentWhole(t *testing.T) {
	s := openLexicalStore(t)
	defer s.Close()
	ctx := t.Context()
	// One line longer than the share, in an item of several segments: no
	// extract is possible, so the segment is released whole as first-fit would.
	text := strings.Repeat("The harbor crane is offline until Monday. ", 150)
	source, _ := seedAuditItem(t, s, "port", text)
	allowSource(t, s, source)
	req := auditRequest(source)
	req.Budget.Limit = 8192
	result, err := s.Query(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Passages) == 0 {
		t.Fatal("lineless segment released nothing")
	}
	for _, p := range result.Passages {
		if p.Extract || uint64(len(p.Text)) <= req.Budget.Limit/4 || len(p.Text) == len(text) {
			t.Fatalf("passage %d bytes extract=%v, want a whole sub-item segment over the share", len(p.Text), p.Extract)
		}
	}
	if _, err := s.VerifyTrails(ctx, []mousa.SourceTrailID{result.Trail.ID}); err != nil {
		t.Fatalf("verify lineless trail: %v", err)
	}
}
