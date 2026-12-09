package store

// Notes owns this table. Only a non-empty Notes write creates it, inside
// that write's transaction; keep it out of fresh-store DDL, migrations and
// busy-send core checks. The Row foreign key also serves older binaries'
// expiry and operator deletion without Notes-specific cleanup.
const (
	notesTable = "notes"
	notesDDL   = `CREATE TABLE IF NOT EXISTS ` + notesTable + ` (
 instance_id TEXT NOT NULL REFERENCES spawns(instance_id) ON DELETE CASCADE,
 conversation_id TEXT NOT NULL,
 text TEXT NOT NULL CHECK (text <> ''),
 PRIMARY KEY (instance_id, conversation_id)
);`
)
