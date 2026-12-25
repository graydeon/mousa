package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/graydeon/mousa/internal/mousa"
)

// maxReadReason bounds the reason on each line of the read log.
const maxReadReason = 1 << 10

// appendReads appends one line per unique released item. The file is a plain
// append-only text log: no locking, rotation, or fsync beyond the operating
// system's ordinary file write semantics.
func appendReads(storePath string, at time.Time, agent, why string, items []mousa.ReadItem) error {
	if len(items) == 0 {
		return nil
	}
	at = at.UTC()
	seen := make(map[mousa.ReadItem]struct{}, len(items))
	reason := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, why)
	if len(reason) > maxReadReason {
		reason = strings.ToValidUTF8(reason[:maxReadReason], "")
	}
	if reason == "" {
		reason = "-"
	}
	agent = readIdentity(agent)
	stamp := at.Unix()
	var lines strings.Builder
	for _, item := range items {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		fmt.Fprintf(&lines, "%d %s %s %s\n", stamp, agent, readIdentity(item.ItemID), reason)
	}
	name := filepath.Join(filepath.Dir(storePath), "reads-"+at.Format("2006-01")+".log")
	file, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(lines.String())
	return errors.Join(writeErr, file.Close())
}

// readIdentity keeps one agent or item identity in one space-separated field
// without losing ordinary Unicode or path punctuation.
func readIdentity(value string) string {
	if value == "" {
		return "-"
	}
	if value == "-" {
		return "%2D"
	}
	needsEscape := func(r rune) bool {
		return r == '%' || unicode.IsSpace(r) || unicode.IsControl(r)
	}
	if utf8.ValidString(value) && strings.IndexFunc(value, needsEscape) < 0 {
		return value
	}
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for len(value) != 0 {
		r, size := utf8.DecodeRuneInString(value)
		part := value[:size]
		if r == utf8.RuneError && size == 1 || needsEscape(r) {
			for i := range len(part) {
				out.WriteByte('%')
				out.WriteByte(hex[part[i]>>4])
				out.WriteByte(hex[part[i]&15])
			}
		} else {
			out.WriteString(part)
		}
		value = value[size:]
	}
	return out.String()
}

// logReads surfaces a logging failure without turning a completed read into a
// failed read.
func logReads(storePath, agent, why string, items []mousa.ReadItem) {
	if err := appendReads(storePath, time.Now(), agent, why, items); err != nil {
		fmt.Fprintf(os.Stderr, "mousa: append read log: %v\n", err)
	}
}

func passageReadItems(passages []mousa.Passage) []mousa.ReadItem {
	items := make([]mousa.ReadItem, 0, len(passages))
	for _, passage := range passages {
		items = append(items, mousa.ReadItem{SourceID: passage.SourceID, ItemID: passage.Item})
	}
	return items
}

func directAgent() string { return os.Getenv("MOUSA_HARNESS") }
