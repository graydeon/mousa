// Package gate decides whether one hook event is worth interrupting an agent
// for. The default answer is silence. Every decision carries a reason.
package gate

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/graydeon/mousa/internal/cue"
	"github.com/graydeon/mousa/internal/mousa"
	"github.com/graydeon/mousa/internal/redact"
)

// Recaller is the memory the gate reads: a local store or a served one.
type Recaller interface {
	Query(context.Context, mousa.QueryRequest) (mousa.QueryResult, error)
}

const (
	Injected   = "INJECTED"
	Suppressed = "SUPPRESSED"
)

// Reasons for a decision. NoCue means that the gate did not query at all.
const (
	ReasonFailure        = "failure"
	ReasonThrash         = "thrash"
	ReasonCompact        = "compact"
	ReasonContext        = "context"
	ReasonNoCue          = "no_cue"
	ReasonBelowThreshold = "below_threshold"
	ReasonShadowed       = "shadowed"
	ReasonCooldown       = "cooldown"
	ReasonBudgetExceeded = "budget_exceeded"
	ReasonSuperseded     = "superseded"
	ReasonTimeout        = "timeout"
	ReasonError          = "error"
)

// DefaultBudgetBytes bounds the injected text, including its source links.
const DefaultBudgetBytes = 400

// Decision is one audited outcome. Text is set only when Action is Injected.
type Decision struct {
	Action string
	Reason string
	Items  []mousa.ReadItem
	Text   string
}

// Config tunes the gate. Windows and cooldowns count tool calls of one session.
type Config struct {
	Collection  string
	BudgetBytes int
	// CompactBytes bounds the text restored after a compaction.
	CompactBytes int
	// Cooldown separates two injections. 20 calls caps the rate at 5%.
	Cooldown int64
	// PathCooldown separates two notes from the same path.
	PathCooldown int64
	// SignatureWindow is how recent the previous occurrence of a repeated error is.
	SignatureWindow int64
	// Edits of one file without a passing test that count as thrash.
	Edits int64
	TTL   time.Duration
}

// DefaultConfig returns the values the hook runs with.
func DefaultConfig() Config {
	return Config{
		Collection: "recall", BudgetBytes: DefaultBudgetBytes, CompactBytes: 1200,
		Cooldown: 20, PathCooldown: 50, SignatureWindow: 30, Edits: 3, TTL: 14 * 24 * time.Hour,
	}
}

const (
	queryLimit   = 5
	queryBytes   = 8 << 10
	touchedLimit = 500
	compactNotes = 5
)

// Gate holds what one decision needs. Now is the clock.
type Gate struct {
	State    *State
	Recaller Recaller
	Config   Config
	Now      func() time.Time
}

// trigger is why the gate looks into memory, and what a passage must say to be
// worth showing.
type trigger struct {
	reason    string
	query     string
	signature string
	// terms are the distinctive terms of the signature or command.
	terms []string
	// entities are the hosts and units, at least one of which must be named.
	entities []string
	// file is a repeatedly edited path below repo.
	file, repo string
}

// Decide returns the decision for one hook event. A decision with ReasonNoCue
// did not query memory. The error explains ReasonError and ReasonTimeout.
func (g *Gate) Decide(ctx context.Context, event cue.Event) (Decision, error) {
	decision, err := g.decide(ctx, event)
	if err != nil {
		decision = suppressed(ReasonError)
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			decision = suppressed(ReasonTimeout)
		}
	}
	return decision, err
}

func suppressed(reason string, passages ...mousa.Passage) Decision {
	return Decision{Action: Suppressed, Reason: reason, Items: readItems(passages)}
}

func readItems(passages []mousa.Passage) []mousa.ReadItem {
	var items []mousa.ReadItem
	for _, p := range passages {
		items = append(items, mousa.ReadItem{SourceID: p.SourceID, ItemID: p.Item})
	}
	return items
}

func (g *Gate) decide(ctx context.Context, event cue.Event) (Decision, error) {
	if event.SessionID == "" {
		return suppressed(ReasonNoCue), nil
	}
	switch event.Name {
	case cue.PostToolUse, cue.PostToolUseFailure:
	case cue.SessionStart, cue.SessionStartCompact:
		if event.Source != "" && event.Source != "compact" {
			return suppressed(ReasonNoCue), nil
		}
		return g.compact(ctx, event.SessionID)
	default:
		return suppressed(ReasonNoCue), nil
	}
	call, lastInjected, found, err := g.observe(ctx, event)
	if err != nil {
		return Decision{}, err
	}
	if found == nil {
		return suppressed(ReasonNoCue), nil
	}
	if lastInjected != 0 && call-lastInjected < g.Config.Cooldown {
		return suppressed(ReasonCooldown), nil
	}
	passages, err := g.recall(ctx, found.query)
	if err != nil {
		return Decision{}, err
	}
	var relevant, superseded []mousa.Passage
	replacements := make(map[mousa.SHA256]bool)
	for _, p := range passages {
		if p.Note != nil && len(p.Note.SupersededBy) != 0 {
			for _, id := range p.Note.SupersededBy {
				replacements[id] = true
			}
			if found.matches(p) {
				superseded = append(superseded, p)
			}
		} else if found.matches(p) {
			relevant = append(relevant, p)
		}
	}
	if len(relevant) == 0 {
		if len(superseded) != 0 {
			return suppressed(ReasonSuperseded, superseded...), nil
		}
		return suppressed(ReasonBelowThreshold), nil
	}
	// An exact match goes first; the rest keep the order of the store.
	slices.SortStableFunc(relevant, func(a, b mousa.Passage) int {
		return cmp.Compare(btoi(found.exact(b)), btoi(found.exact(a)))
	})
	return g.release(ctx, event.SessionID, call, *found, relevant, replacements)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// observe records the call and returns its trigger, or nil. The order is
// failure, then repeated edits, then the first use of a host or unit.
func (g *Gate) observe(ctx context.Context, event cue.Event) (call, injected int64, found *trigger, err error) {
	c := cue.Extract(event)
	terms := cue.Terms(c.Signature)
	now := g.Now()
	err = g.State.update(ctx, func(tx *sql.Tx) error {
		if call, injected, err = countCall(ctx, tx, event.SessionID, now, g.Config.TTL); err != nil {
			return err
		}
		if c.Passed {
			if _, err := tx.ExecContext(ctx, `DELETE FROM seen WHERE session = ? AND kind = ?`, event.SessionID, kindEdited); err != nil {
				return err
			}
		}
		for _, path := range c.Touched {
			if _, err := see(ctx, tx, event.SessionID, kindTouched, path, call, now, 0); err != nil {
				return err
			}
		}
		var fresh []string
		entities := slices.Concat(c.Hosts, c.Units)
		for _, entity := range entities {
			n, err := see(ctx, tx, event.SessionID, kindEntity, entity, call, now, 0)
			if err != nil {
				return err
			}
			if n == 1 {
				fresh = append(fresh, entity)
			}
		}
		if c.Edited != "" {
			n, err := see(ctx, tx, event.SessionID, kindEdited, c.Edited, call, now, 0)
			if err != nil {
				return err
			}
			if n%g.Config.Edits == 0 {
				found = &trigger{reason: ReasonThrash, file: c.Edited}
			}
		}
		switch {
		case len(terms) != 0:
			// Output without one distinctive term, like a bare "FAIL", would
			// match any note about any failure.
			n, err := see(ctx, tx, event.SessionID, kindSignature, c.Signature, call, now, g.Config.SignatureWindow)
			if err != nil {
				return err
			}
			found = &trigger{reason: ReasonFailure, query: strings.Join(terms, " "), signature: c.Signature, terms: terms}
			if n > 1 {
				found.reason = ReasonThrash
			}
		case found == nil && len(fresh) != 0:
			// The entity alone would match every note about a busy host, so the
			// passage must share another word of the command too. A repository is
			// no trigger at all: every session has one from its first call.
			found = &trigger{reason: ReasonContext, entities: fresh}
			for _, term := range cue.Terms(redact.Text(c.Command)) {
				if !slices.ContainsFunc(entities, func(entity string) bool { return strings.Contains(entity, term) || strings.Contains(term, entity) }) {
					found.terms = append(found.terms, term)
				}
			}
			if len(found.terms) == 0 {
				found = nil
				return nil
			}
			found.terms = found.terms[:min(len(found.terms), 16)]
			found.query = strings.Join(slices.Concat(fresh, found.terms), " ")
			found.query = strings.ToValidUTF8(found.query[:min(len(found.query), 1024)], "")
		}
		return nil
	})
	if err == nil && found != nil && found.file != "" {
		found.repo = cue.RepoRoot(filepath.Dir(found.file))
		name := filepath.Base(found.file)
		found.query = name
		if relative, err := filepath.Rel(found.repo, found.file); found.repo != "" && err == nil {
			found.query = filepath.Base(found.repo) + " " + relative
			found.file = relative
		}
	}
	return call, injected, found, err
}

// recall asks for superseded notes too: they name the revision that replaced
// them, which decides whether a path that was already shown is worth another
// look. They are never shown.
func (g *Gate) recall(ctx context.Context, query string) ([]mousa.Passage, error) {
	result, err := g.Recaller.Query(ctx, mousa.QueryRequest{
		Scope: mousa.Scope{Collection: g.Config.Collection}, Texts: []string{query}, Mode: mousa.QueryLexical,
		Budget: mousa.Budget{Unit: mousa.BudgetBytes, Limit: queryBytes}, Limit: queryLimit, IncludeSuperseded: true,
	})
	return result.Passages, err
}

// errLost ends the release transaction without a change.
var errLost = errors.New("not released")

// release picks what is still news to this session, renders it and claims it in
// one transaction, so parallel hooks cannot show the same note twice.
func (g *Gate) release(ctx context.Context, session string, call int64, found trigger, relevant []mousa.Passage, replacements map[mousa.SHA256]bool) (Decision, error) {
	var decision Decision
	err := g.State.update(ctx, func(tx *sql.Tx) error {
		var last int64
		if err := tx.QueryRowContext(ctx, `SELECT injected FROM session WHERE id = ?`, session).Scan(&last); err != nil {
			return err
		}
		past, err := injections(ctx, tx, session)
		if err != nil {
			return err
		}
		touched, err := recent(ctx, tx, session, kindTouched, touchedLimit)
		if err != nil {
			return err
		}
		reason := ""
		news := func(p mousa.Passage) bool {
			switch {
			case slices.ContainsFunc(past, func(i injection) bool { return i.item == itemKey(p) }), alreadyRead(p, touched):
				reason = cmp.Or(reason, ReasonShadowed)
				return false
			case (p.Note == nil || !replacements[p.Note.ID]) && p.Path != mousa.DefaultNotePath &&
				slices.ContainsFunc(past, func(i injection) bool { return i.path == p.Path && call-i.call < g.Config.PathCooldown }):
				reason = cmp.Or(reason, ReasonCooldown)
				return false
			}
			return true
		}
		top := slices.IndexFunc(relevant, news)
		if top < 0 {
			decision = suppressed(reason, relevant...)
			return errLost
		}
		// A parallel hook may have injected since this call was counted.
		if last != 0 && call-last < g.Config.Cooldown {
			decision = suppressed(ReasonCooldown, relevant[top])
			return errLost
		}
		rivals := conflicting(relevant[top], relevant)
		shown := []mousa.Passage{relevant[top]}
		for _, rival := range rivals {
			if news(rival) {
				shown = append(shown, rival)
			}
		}
		slices.SortStableFunc(shown, func(a, b mousa.Passage) int { return cmp.Compare(writtenAt(b), writtenAt(a)) })
		text, shown := render(found, shown, 1+len(rivals), g.Config.BudgetBytes)
		if text == "" {
			decision = suppressed(ReasonBudgetExceeded, relevant[top])
			return errLost
		}
		for _, p := range shown {
			if _, err := tx.ExecContext(ctx, `INSERT INTO injected (session, item, path, query, call, at) VALUES (?, ?, ?, ?, ?, ?)`,
				session, itemKey(p), p.Path, found.query, call, g.Now().UnixMicro()); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE session SET injected = ? WHERE id = ?`, call, session); err != nil {
			return err
		}
		decision = Decision{Action: Injected, Reason: found.reason, Items: readItems(shown), Text: text}
		return nil
	})
	if errors.Is(err, errLost) {
		err = nil
	}
	return decision, err
}

// compact restores what a compaction dropped: the notes shown earlier that are
// still current.
func (g *Gate) compact(ctx context.Context, session string) (Decision, error) {
	var past []injection
	err := g.State.update(ctx, func(tx *sql.Tx) error {
		var err error
		past, err = injections(ctx, tx, session)
		return err
	})
	if err != nil {
		return Decision{}, err
	}
	var notes []mousa.Passage
	for _, i := range past[:min(len(past), compactNotes)] {
		// The query that found a note finds it again unless it was replaced,
		// moved or hidden. A note that cannot be checked is left out.
		passages, err := g.recall(ctx, i.query)
		if err != nil {
			break
		}
		for _, p := range passages {
			if itemKey(p) == i.item && (p.Note == nil || len(p.Note.SupersededBy) == 0) {
				notes = append(notes, p)
			}
		}
	}
	text, shown := renderCompact(notes, g.Config.CompactBytes)
	if text == "" {
		return suppressed(ReasonNoCue), nil
	}
	return Decision{Action: Injected, Reason: ReasonCompact, Items: readItems(shown), Text: text}, nil
}
