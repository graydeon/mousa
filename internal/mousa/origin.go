package mousa

import (
	"strings"
	"unicode/utf8"
)

// OriginItemID is the local item identity derived from one external memory
// record. origin_system cannot contain '/', so the pair is injective.
func OriginItemID(system, id string) string { return system + "/" + id }

// ValidateOriginPair checks the portable import lineage fields. The combined
// item identity stays within the existing local-item identity bound.
func ValidateOriginPair(system, id string) error {
	if !validOriginSystem(system) {
		return newValidationError("origin_system", ValidationCodeInvalidValue, "must be lowercase ASCII letters, digits, '.', '_' or '-', starting with a letter or digit, at most 64 bytes", nil)
	}
	if id == "" || !utf8.ValidString(id) || len(OriginItemID(system, id)) > 4096 || strings.IndexByte(id, 0) >= 0 {
		return newValidationError("origin_id", ValidationCodeInvalidValue, "must be non-empty UTF-8 without NUL, with the combined origin item ID at most 4096 bytes", nil)
	}
	return nil
}

func validOriginSystem(system string) bool {
	if system == "" || len(system) > 64 {
		return false
	}
	for i := range len(system) {
		c := system[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
		case i != 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}
