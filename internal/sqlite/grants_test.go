package sqlite

import (
	"slices"
	"testing"

	"github.com/graydeon/mousa/internal/mousa"
)

func TestWritableLocalItemIDsHonorsPathScopeAndSourceAccess(t *testing.T) {
	ctx := t.Context()
	store := openLexicalStore(t)
	defer store.Close()

	sourceID, err := mousa.NewSourceID("mousa-jsonl", "docs")
	if err != nil {
		t.Fatal(err)
	}
	source := mousa.Source{Schema: mousa.SourceSchema, ID: sourceID, Namespace: "mousa-jsonl", ExternalSourceID: "docs"}
	for _, item := range []struct {
		id   string
		text string
	}{
		{"a/one", "alpha inside the writable prefix"},
		{"moved-in", "bravo moved into the writable prefix"},
		{"a/moved-out", "charlie moved out of the writable prefix"},
		{"b/two", "delta outside the writable prefix"},
	} {
		seedLocalItem(t, store, source, item.id, item.text)
	}
	if _, err := store.SetDocumentPath(ctx, source.ID, "moved-in", "a/moved-in", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetDocumentPath(ctx, source.ID, "a/moved-out", "b/moved-out", "test"); err != nil {
		t.Fatal(err)
	}
	allowSource(t, store, source.ID)
	if err := store.SetGrants(ctx, []mousa.GrantEvent{
		{Principal: "writer", Direction: mousa.GrantWrite, State: mousa.EventOn, Target: "path:docs:a/"},
	}); err != nil {
		t.Fatal(err)
	}

	items, err := store.WritableLocalItemIDs(ctx, "writer", source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a/one", "moved-in"}; !slices.Equal(items, want) {
		t.Fatalf("writable items = %v, want item IDs whose current paths are under a/: %v", items, want)
	}
	if _, err := store.WritableLocalItemIDs(ctx, "ungranted", source.ID); !IsCode(err, CodeAccessDenied) {
		t.Fatalf("ungranted principal error = %v, want access denied", err)
	}
	if _, _, err := store.SetSourceAccess(ctx, source.ID, mousa.SourceAccessDeny, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WritableLocalItemIDs(ctx, "writer", source.ID); !IsCode(err, CodeAccessDenied) {
		t.Fatalf("denied source error = %v, want access denied", err)
	}
}
