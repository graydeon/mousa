package mousa

import (
	"bytes"
	"fmt"
	"strings"
)

type GrantDirection string

const (
	GrantRead  GrantDirection = "read"
	GrantWrite GrantDirection = "write"
)

type EventState string

const (
	EventOn  EventState = "on"
	EventOff EventState = "off"
)

// Event fields are in canonical key order, as in accessEventWire.
type GrantEvent struct {
	Actor          string         `json:"actor"`
	Direction      GrantDirection `json:"direction"`
	OccurredAtUsec int64          `json:"occurred_at_usec"`
	Principal      string         `json:"principal"`
	State          EventState     `json:"state"`
	Target         string         `json:"target"`
}

type CollectionMemberEvent struct {
	Actor          string     `json:"actor"`
	Collection     string     `json:"collection"`
	OccurredAtUsec int64      `json:"occurred_at_usec"`
	SourceID       SourceID   `json:"source_id"`
	State          EventState `json:"state"`
}

func ParseGrantTarget(target string) (source SourceID, collection, prefix string, err error) {
	switch kind, value, _ := strings.Cut(target, ":"); {
	case target == "all":
		return SourceID{}, "", "", nil
	case kind == "source":
		source, err = NewSourceID("mousa-jsonl", value)
		return source, "", "", err
	case kind == "collection" && ValidCollectionName(value):
		return SourceID{}, value, "", nil
	case kind == "path":
		separator := strings.LastIndexByte(value, ':')
		if separator < 0 || !ValidPath(strings.TrimSuffix(value[separator+1:], "/")) {
			return SourceID{}, "", "", fmt.Errorf("invalid path grant prefix")
		}
		source, err = NewSourceID("mousa-jsonl", value[:separator])
		return source, "", value[separator+1:], err
	default:
		return SourceID{}, "", "", fmt.Errorf("grant target must be source:ID, collection:NAME, path:SOURCE:PREFIX or all")
	}
}

func validateEvent(actor string, at int64, state EventState) error {
	if at <= 0 || at > maxJSONSafeInteger || (state != EventOn && state != EventOff) {
		return fmt.Errorf("invalid event time or state")
	}
	return validateActor(actor)
}

func (event GrantEvent) Validate() error {
	if !ValidPrincipalID(event.Principal) || (event.Direction != GrantRead && event.Direction != GrantWrite) {
		return fmt.Errorf("invalid grant principal or direction")
	}
	if _, _, _, err := ParseGrantTarget(event.Target); err != nil {
		return err
	}
	return validateEvent(event.Actor, event.OccurredAtUsec, event.State)
}

func (event CollectionMemberEvent) Validate() error {
	if !ValidCollectionName(event.Collection) || event.SourceID == (SourceID{}) {
		return fmt.Errorf("invalid collection member")
	}
	return validateEvent(event.Actor, event.OccurredAtUsec, event.State)
}

type permissionEvent interface {
	GrantEvent | CollectionMemberEvent
	Validate() error
}

func EncodePermissionEvent[T permissionEvent](event T) ([]byte, error) {
	if err := event.Validate(); err != nil {
		return nil, err
	}
	data, err := encodeEvent(event)
	if err == nil && (bytes.Contains(data, []byte(`\u2028`)) || bytes.Contains(data, []byte(`\u2029`))) {
		// JSON escapes these two characters for JavaScript compatibility;
		// canonical JSON keeps them literal. Preserve escaped backslashes.
		data = []byte(strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029").Replace(string(data)))
	}
	return data, err
}

func DecodePermissionEvent[T permissionEvent](data []byte) (T, error) {
	var event T
	if err := decodeJSONContract(data, &event); err != nil {
		return event, err
	}
	encoded, err := EncodePermissionEvent(event)
	if err != nil {
		return event, err
	}
	if !bytes.Equal(encoded, data) {
		return event, fmt.Errorf("permission event is not canonical")
	}
	return event, nil
}
