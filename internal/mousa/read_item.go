package mousa

// ReadItem identifies one logical item whose text was released. It is used
// only for read-log reporting and is not part of a serialized record.
type ReadItem struct {
	SourceID SourceID
	ItemID   string
}
