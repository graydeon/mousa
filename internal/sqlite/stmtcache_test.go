package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The cache must never hand out a statement whose rows are still open: an
// inner run of the same SQL would reset the outer cursor mid-iteration.
func TestStatementCacheNestedSameQuery(t *testing.T) {
	// A reset outer cursor can spin forever; the deadline turns that into a failure.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	db, err := connect(ctx, filepath.Join(t.TempDir(), "s.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE t(v INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for v := range 3 {
		if _, err := db.ExecContext(ctx, `INSERT INTO t(v) VALUES(?)`, v); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const query = `SELECT v FROM t WHERE v >= ? ORDER BY v`
	outer, err := conn.QueryContext(ctx, query, 0)
	if err != nil {
		t.Fatal(err)
	}
	var seen []int
	for outer.Next() {
		var v int
		if err := outer.Scan(&v); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, v)
		if len(seen) > 3 {
			t.Fatalf("outer cursor restarted: %v", seen)
		}
		var inner int
		if err := conn.QueryRowContext(ctx, query, 2).Scan(&inner); err != nil || inner != 2 {
			t.Fatalf("inner query = (%d, %v)", inner, err)
		}
	}
	if err := outer.Close(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || seen[0] != 0 || seen[2] != 2 {
		t.Fatalf("outer rows = %v, want [0 1 2]", seen)
	}
	// After release the cached statement is reused with fresh bindings.
	var count int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM t WHERE v >= ?`, 1).Scan(&count); err != nil || count != 2 {
		t.Fatalf("count = (%d, %v)", count, err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM t WHERE v >= ?`, 0).Scan(&count); err != nil || count != 3 {
		t.Fatalf("reused count = (%d, %v)", count, err)
	}
	// A schema change after caching is picked up, and scripts still run.
	if _, err := conn.ExecContext(ctx, `ALTER TABLE t ADD COLUMN w INTEGER DEFAULT 7; UPDATE t SET w = v`); err != nil {
		t.Fatal(err)
	}
	var w int
	if err := conn.QueryRowContext(ctx, `SELECT w FROM t WHERE v >= ? ORDER BY v DESC`, 0).Scan(&w); err != nil || w != 2 {
		t.Fatalf("w = (%d, %v)", w, err)
	}
}

// The same cached SQL, warmed on a pooled reader and on the writer, must
// recompile after another connection changes the schema.
func TestStatementCacheReusedAcrossSchemaChange(t *testing.T) {
	ctx := t.Context()
	s := openLexicalStore(t)
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE review_schema(v INTEGER)`); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO review_schema(v) VALUES(?)`
	const selectAll = `SELECT * FROM review_schema ORDER BY v`
	if _, err := s.db.ExecContext(ctx, insert, 1); err != nil {
		t.Fatal(err)
	}
	reader, err := s.reader().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var v, w int
	if err := reader.QueryRowContext(ctx, selectAll).Scan(&v); err != nil || v != 1 {
		t.Fatalf("warm read: %d, %v", v, err)
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE review_schema ADD COLUMN w INTEGER NOT NULL DEFAULT 7`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, insert, 2); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRowContext(ctx, selectAll).Scan(&v, &w); err != nil || v != 1 || w != 7 {
		t.Fatalf("same cached read after external DDL: %d, %d, %v", v, w, err)
	}
}
