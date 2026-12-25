package mousa

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"regexp"
	"strings"
)

// DefaultNotePath is where a note lives until it is moved.
const DefaultNotePath = "unsorted"

// pathPattern is a slash-delimited path of lowercase segments. A document
// item stored without a path keeps its literal item ID instead; ValidItemPath
// checks that exception where the item ID is known, never this pattern.
var pathPattern = regexp.MustCompile(`^[a-z0-9_][a-z0-9._-]*(/[a-z0-9_][a-z0-9._-]*)*$`)

const maxPathBytes = 256

// ValidPath reports whether path is a store path: lowercase ASCII segments of
// letters, digits, '.', '_' and '-' joined by single slashes. ValidItemPath
// adds the locations derived from an item ID.
func ValidPath(path string) bool {
	return len(path) <= maxPathBytes && pathPattern.MatchString(path)
}

// ValidItemPath reports whether path can hold the item. A document stored
// without a path sits at its literal item ID, which need not be a valid path.
// Hiding it or moving its prefix keeps that ID, or its end after a slash,
// below a valid path.
func ValidItemPath(path, itemID string) bool {
	if path == "" {
		return false
	}
	if ValidPath(path) || path == itemID {
		return true
	}
	for tail, more := itemID, true; more; _, tail, more = strings.Cut(tail, "/") {
		if above, ok := strings.CutSuffix(path, "/"+tail); ok && tail != "" && ValidPath(above) {
			return true
		}
	}
	return false
}

// LogKindPathMove names the path-move record kind in the store log.
const LogKindPathMove = "path_move"

// PathMoveEntry records one item's path change inside a move.
type PathMoveEntry struct {
	ItemID  string `json:"item_id"`
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
}

// PathMove is the canonical record of one move operation. Its identity is the
// SHA-256 of its canonical bytes, which carry the global log sequence it was
// committed under, so the record names its own position.
type PathMove struct {
	Actor    string          `json:"actor"`
	Records  []PathMoveEntry `json:"records"`
	Seq      uint64          `json:"seq"`
	SourceID SourceID        `json:"source_id"`
}

// MoveSelector picks the items one move touches: exactly one of a note
// identity, a document item ID, or a literal path prefix rewritten to To.
type MoveSelector struct {
	NoteID SHA256
	ItemID string
	Prefix string
	To     string
	// Hide moves the selection under HiddenPrefix, keeping each old path
	// after it, instead of to To.
	Hide bool
}

// HiddenPrefix is the reserved path for hidden items: query leaves them out
// unless asked, and moving them back unhides them.
const HiddenPrefix = "hidden/"

// EncodePathMove returns the canonical record bytes and the move identity:
// RFC 8785 JSON with no trailing newline, hashed once.
func EncodePathMove(move PathMove) ([]byte, SHA256, error) {
	data, err := encodePathMove(move)
	if err != nil {
		return nil, SHA256{}, err
	}
	return data, SHA256(sha256.Sum256(data)), nil
}

func encodePathMove(move PathMove) ([]byte, error) {
	if err := move.validate(); err != nil {
		return nil, err
	}
	return canonicalLogJSON(move)
}

// DecodePathMove accepts only the exact canonical bytes of a valid move.
func DecodePathMove(data []byte) (PathMove, error) {
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return PathMove{}, err
	}
	var move PathMove
	if err := decodeJSONContract(data, &move); err != nil {
		return PathMove{}, err
	}
	canonical, err := encodePathMove(move)
	if err != nil {
		return PathMove{}, err
	}
	if !bytes.Equal(canonical, data) {
		return PathMove{}, errors.New("path move bytes are not canonical")
	}
	return move, nil
}

func (move PathMove) validate() error {
	if move.SourceID == (SourceID{}) {
		return errors.New("path move has a zero source id")
	}
	if move.Seq == 0 || move.Seq > maxJSONSafeInteger {
		return errors.New("path move has an invalid sequence")
	}
	if err := validateActor(move.Actor); err != nil {
		return err
	}
	if len(move.Records) == 0 {
		return errors.New("path move has no records")
	}
	for i, entry := range move.Records {
		if entry.ItemID == "" {
			return errors.New("path move record has an empty item id")
		}
		if i > 0 && entry.ItemID <= move.Records[i-1].ItemID {
			return errors.New("path move records are not sorted unique item ids")
		}
		if !ValidItemPath(entry.NewPath, entry.ItemID) {
			return errors.New("path move record has an invalid destination path")
		}
		if !ValidItemPath(entry.OldPath, entry.ItemID) {
			return errors.New("path move record has an invalid old path")
		}
		if entry.OldPath == entry.NewPath {
			return errors.New("path move record names its own path as the destination")
		}
	}
	return nil
}
