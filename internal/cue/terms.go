package cue

import (
	"strings"
	"unicode"
)

// generic holds words that say nothing about which error or command this is.
// Placeholders that Signature writes are in it too.
var generic = func() map[string]bool {
	words := make(map[string]bool)
	for word := range strings.FieldsSeq(`
		a an and any are as at be been before after because but by can cannot can't could
		did do does don't for from had has have if in into is it its may more must no not
		of on only or our out so than that the their then there this to too use used using
		was were when while will with without you your
		abort aborted access argument arguments bad call caught code command connection
		connect core could denied directory does doesn't dumped err error errors exception
		exist exists exit exited expected fail failed failing failure failures fatal file
		files find found got info internal invalid last line lines main message missing most
		module name nil none null object open operation package panic permission permitted
		process read recent refused reason request response returned signal status string
		success such syntax test tests timed timeout traceback true false type unable
		undefined unexpected unknown unreachable unrecognized value warning write
		col column hex id pid time tmp n
		bash cat curl echo exec get journalctl list ls run scp sh show ssh start status
		sudo systemctl wget
		redacted assign assignment authorization bearer-token curl-user url-password high-entropy`) {
		words[word] = true
	}
	return words
}()

// Terms returns the distinct distinctive tokens of text in order: lowercase,
// three bytes or longer, not generic and not a number. A path, a hostname or a
// dotted name stays one token, so it matches as a whole or not at all.
func Terms(text string) []string {
	var terms []string
	seen := make(map[string]bool)
	for _, token := range tokens(text) {
		if len(token) < 3 || generic[token] || seen[token] || strings.IndexFunc(token, unicode.IsLetter) < 0 && strings.Count(token, ".") != 3 {
			continue
		}
		seen[token] = true
		terms = append(terms, token)
	}
	return terms
}

// TokenSet returns every token of text, and for a compound token its parts, so
// "worker" finds "worker.service" but "worker.service" never finds "worker".
func TokenSet(text string) map[string]bool {
	set := make(map[string]bool)
	for _, token := range tokens(text) {
		set[token] = true
		if strings.ContainsAny(token, "/.@") {
			for part := range strings.FieldsFuncSeq(token, func(r rune) bool { return r == '/' || r == '.' || r == '@' }) {
				set[part] = true
			}
		}
	}
	return set
}

func tokens(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("\"'`‘’“”:=,;()[]{}<>|&!?*#", r)
	})
	kept := fields[:0]
	for _, field := range fields {
		if field = strings.TrimRight(strings.TrimLeft(field, "-+$"), ".-/"); field != "" {
			kept = append(kept, field)
		}
	}
	return kept
}
