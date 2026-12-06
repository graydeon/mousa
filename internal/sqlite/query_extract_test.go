package sqlite

import (
	"crypto/sha256"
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
}
