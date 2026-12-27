-- +goose Up
-- Steering input a running turn accepted (Run.Inject) and has not yet stored
-- as a message. The transcript's nanite.input.pending record adds a row; the
-- message that folds the input in (its nanite_inputs) removes it, in the
-- same projection transaction. A row left after a crash is folded into the
-- opening message of the conversation's next turn, ahead of its text.
CREATE TABLE pending_inputs (
 id TEXT PRIMARY KEY,
 conversation_id TEXT NOT NULL REFERENCES conversations(id),
 turn_id TEXT NOT NULL,
 text TEXT NOT NULL,
 seq INTEGER NOT NULL,
 created_at TEXT NOT NULL
);
CREATE INDEX pending_inputs_conversation ON pending_inputs(conversation_id, seq);

-- +goose Down
DROP INDEX pending_inputs_conversation;
DROP TABLE pending_inputs;
