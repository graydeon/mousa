package gate

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/mousa"
)

const (
	// matchShare of the distinctive terms of an error must be in a passage, and
	// at least matchTerms of them.
	matchShare = 0.75
	matchTerms = 2
	// topicShare of the shorter note's terms in the other makes one topic.
	topicShare = 0.6
	topicTerms = 3
)

// matches is the relevance threshold. A mined note records one exact error, so
// it only ever matches that error.
func (t trigger) matches(p mousa.Passage) bool {
	if t.exact(p) || mined(p.Text) {
		return t.exact(p)
	}
	words := cue.TokenSet(p.Text)
	matched := 0
	for _, term := range t.terms {
		if words[term] {
			matched++
		}
	}
	switch {
	case t.signature != "":
		return matched >= matchTerms && float64(matched) >= matchShare*float64(len(t.terms))
	case t.file != "":
		name := strings.ToLower(filepath.ToSlash(t.file))
		if strings.Contains(name, "/") && !filepath.IsAbs(t.file) && strings.Contains(strings.ToLower(p.Text), name) {
			return true
		}
		return t.repo != "" && words[strings.ToLower(filepath.Base(t.file))] && words[strings.ToLower(filepath.Base(t.repo))]
	}
	return matched != 0 && slices.ContainsFunc(t.entities, func(entity string) bool {
		return words[entity] || words[strings.TrimSuffix(entity, ".service")]
	})
}

func (t trigger) exact(p mousa.Passage) bool {
	return t.signature != "" && field(p.Text, "Error: ") == t.signature
}

func mined(text string) bool { return field(text, "Error: ") != "" && field(text, "Fix: ") != "" }

// field returns the value of a "Name: value" line of a mined note. The error
// is always its first line.
func field(text, name string) string {
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(line, name); ok {
			return strings.TrimSpace(value)
		}
		if name == "Error: " {
			break
		}
	}
	return ""
}

// itemKey identifies what was shown: a note by its ID, which changes with every
// revision, and a document passage by its segment.
func itemKey(p mousa.Passage) string {
	if p.Note != nil {
		return p.Note.ID.String()
	}
	return p.SegmentID.String()
}

func writtenAt(p mousa.Passage) int64 {
	if p.Note != nil {
		return p.Note.CreatedAtUsec
	}
	return cmp.Or(p.OriginAtUsec, p.ActivatedAtUsec)
}

// alreadyRead reports whether the agent opened the passage's own file or a file
// it cites after the passage was written.
func alreadyRead(p mousa.Passage, touched []seenRow) bool {
	cited := []string{p.Path}
	if p.Note == nil {
		cited = append(cited, p.Item)
	} else {
		cited = append(cited, p.Note.Citations...)
	}
	if fix, ok := strings.CutPrefix(field(p.Text, "Fix: "), "edit "); ok {
		cited = append(cited, fix)
	}
	return slices.ContainsFunc(touched, func(row seenRow) bool {
		return row.at >= writtenAt(p) && slices.ContainsFunc(cited, func(name string) bool {
			return strings.ContainsAny(name, "./") && (row.key == name || strings.HasSuffix(row.key, "/"+name))
		})
	})
}

// conflicting returns the other current notes on the topic of p that nothing
// reconciles: they share its path, the store grouped them, they record the same
// error, or they say nearly the same
// words with a different content. Word overlap cannot tell a contradiction from
// an addition, so the rendered tag claims no more than "unreconciled".
func conflicting(p mousa.Passage, all []mousa.Passage) []mousa.Passage {
	var rivals []mousa.Passage
	for _, other := range all {
		if p.Note == nil || other.Note == nil || p.Note.ID == other.Note.ID || p.Text == other.Text {
			continue
		}
		if p.Path == other.Path && p.Path != mousa.DefaultNotePath || slices.Contains(p.Conflicts, other.Note.ID) || sameTopic(p.Text, other.Text) {
			rivals = append(rivals, other)
		}
	}
	return rivals
}

func sameTopic(a, b string) bool {
	if mined(a) || mined(b) {
		return field(a, "Error: ") == field(b, "Error: ")
	}
	terms, others := cue.Terms(a), cue.Terms(b)
	shared := 0
	for _, term := range terms {
		if slices.Contains(others, term) {
			shared++
		}
	}
	return shared >= topicTerms && float64(shared) >= topicShare*float64(min(len(terms), len(others)))
}
