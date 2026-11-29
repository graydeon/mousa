package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	modernsqlite "modernc.org/sqlite"

	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/sqlite"
)

func BenchmarkReceipt(b *testing.B) {
	for _, size := range []int{100_000, 1_000_000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "audit.sqlite")
			call := func(input string, args ...string) []byte {
				b.Helper()
				cmd := exec.CommandContext(b.Context(), cliBinary, append([]string{"-store", path}, args...)...)
				cmd.Stdin = strings.NewReader(input)
				out, err := cmd.CombinedOutput()
				if err != nil {
					b.Fatalf("%v: %v\n%s", args, err, out)
				}
				return out
			}
			call(record("harbor", "Harbor pilot checks the seal.")+"\n", "sync", "--allow", "--source", "fixture")
			call("", "checkpoint", "--init-key")
			out := call("", "query", "--source", "fixture", "harbor")
			var query struct {
				Trail mousa.SourceTrailID `json:"trail"`
			}
			if err := json.Unmarshal(out, &query); err != nil {
				b.Fatal(err)
			}
			connector, err := modernsqlite.NewConnector("file:" + path + "?mode=rw")
			if err != nil {
				b.Fatal(err)
			}
			db := sql.OpenDB(connector)
			_, err = db.ExecContext(b.Context(), `
				WITH RECURSIVE seqs(seq) AS (
					SELECT max(seq)+1 FROM log UNION ALL SELECT seq+1 FROM seqs WHERE seq < ?
				)
				INSERT INTO log(seq, kind, record_id, leaf_hash)
				SELECT seq, 'trail', CAST(printf('%032x', seq) AS BLOB), randomblob(32) FROM seqs
			`, size)
			closeErr := db.Close()
			if err != nil || closeErr != nil {
				b.Fatalf("populate log: %v, close: %v", err, closeErr)
			}
			store, err := sqlite.OpenReadOnly(b.Context(), path)
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()
			keyPath := path + ".checkpoint-key"
			b.Run("emit", func(b *testing.B) {
				encoder := json.NewEncoder(io.Discard)
				for b.Loop() {
					receipt, err := makeReceipt(b.Context(), store, keyPath, query.Trail, nil)
					if err != nil {
						b.Fatal(err)
					}
					if receipt.Checkpoint.TreeSize != uint64(size) {
						b.Fatalf("tree size = %d, want %d", receipt.Checkpoint.TreeSize, size)
					}
					if err := encoder.Encode(receipt); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("verify", func(b *testing.B) {
				receipt, err := makeReceipt(b.Context(), store, keyPath, query.Trail, nil)
				if err != nil {
					b.Fatal(err)
				}
				var wire bytes.Buffer
				if err := json.NewEncoder(&wire).Encode(receipt); err != nil {
					b.Fatal(err)
				}
				for b.Loop() {
					decoded, err := mousa.ParseReceipt(wire.Bytes())
					if err != nil {
						b.Fatal(err)
					}
					if _, err := decoded.Verify(receipt.Checkpoint.PublicKey, ""); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
