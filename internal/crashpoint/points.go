package crashpoint

// Env names the point to hold at (in a crashpoint build).
const Env = "NANITE_TEST_CRASHPOINT"

// The points.
const (
	// FoldProjecting is inside the projection of a message that stores
	// pending input: its transcript record is fsynced, its index transaction
	// (which inserts the message and clears the input) not committed.
	FoldProjecting = "fold-projecting"
	// PendingProjectionFails fails the index projection of the first
	// pending-input record, after the record is fsynced (Fail).
	PendingProjectionFails = "pending-projection-fails"
)
