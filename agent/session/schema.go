package session

// Migrations are the schema upgrades of the tables sessions are stored in,
// in version order, which [Open] applies with database.Migrate under [Name].
// An applied migration is never edited: databases have already recorded it,
// so a change to the tables, or to what their values mean, is always a new
// entry, even an empty one (""): it stops older builds still running from
// writing to them.
var Migrations = []string{
	migrationV1,
	migrationV2,
	migrationV3,
	migrationV4,
}

// migrationV4 changes no table: it gives user messages a meaning they did
// not have. A user message whose message_parts hold a row of type
// 'compaction' is no prompt: it marks where the session was compacted, its
// data the number of tool calls the compaction dropped and the names of the
// tools it kept, as {"dropped_calls":12,"kept_tools":["question","todo"]}.
// The runs after it send none of the tool calls of the agent messages before
// it, but those of the tools it kept, as app.CompactHistory leaves them out;
// the messages stay stored whole. An older build reads such a part as empty text, and
// would send the message as an empty prompt and the calls in full, so the
// step stops it from using the tables.
const migrationV4 = ``

// migrationV3 changes no table: it gives system messages a meaning they did
// not have. A system message's message_parts row of type 'toolset' is the
// whole set of tools the model may call from that message on, its data the
// tools in order, as {"tools":[{"name":...,"description":...,
// "input_schema":...}]}; an empty list leaves no tools, and a system message
// without such a row, as one of text alone, leaves the tools in force as
// they were. The set is the one flow's run had, and a run whose tools differ
// from those in force stores a system message with its own, so that the
// stored sets follow flow's tools. An older build reads such a part as empty
// text and stores no sets, so the step stops it from using the tables.
const migrationV3 = ``

// migrationV2 stores a message's provider apart from its model, in a
// provider column, and its model without it, in "model:option:effort" form
// with the model's whole catalog ID, as agent.Variant.Ref writes it, such as
// lab-a/model-a:fast:xhigh. Both are empty when the model is not known.
//
// It rewrites no rows: the first release shipped it with migrationV1, so no
// released database stores a model in the older form. The column has a
// default only because SQLite adds no NOT NULL column without one; every
// insert names it.
const migrationV2 = `
ALTER TABLE messages ADD COLUMN provider TEXT NOT NULL DEFAULT '';
`

// migrationV1 creates the tables.
//
// A session's row is written with its first message, at created_at, so a new
// session has none. Sessions belong to a project, whose table is package
// database's.
//
// Messages form a tree through parent_id, and a session reads back the path
// from its root to head_id; forward_id is the leaf a redo returns to. NULL
// stands for none in all three: a root message has no parent, and a session
// that shows no messages, or has nothing to redo, has no head or forward. A
// message's model is the variant that produced it, or that a prompt was sent
// to, in "provider/model:option:effort" form, such as
// provider-a/model-a:fast:xhigh: the catalog variant's option, which
// prices its usage, is left out for the default variant, and the effort when
// the provider chose it. Telling the option and the effort from the rest of
// the model ID takes the catalog. migrationV2 stores the provider in a column
// of its own.
//
// Foreign keys hold every link: a message's session, its parent, which is a
// message of the same session, and a session's head and forward, which are
// messages of the session. Sessions and messages reference each other, and a
// session's row is written after its first message, so the keys are checked
// when the transaction commits.
//
// A message's type says what it is for, as message.Type names it: 'chat'
// for the session's conversation, or another type, such as 'title', for the
// forks that AppendFork stores below a message. A type is lowercase ASCII
// letters, digits and underscores, led by a letter, and a role is one of the
// names message.Role writes; the table refuses any other value. The head
// never rests on a fork, and the reads of the conversation leave forks out,
// but deleting the message one hangs from deletes it too. A message's
// updated_at is when it last changed; a stored message does not change, so
// it is its created_at.
//
// Deleting removes rows. Deleting a session removes its messages, whose
// parts follow them, through the foreign keys. DeleteMessage removes a
// message and every message below it itself, rather than through a key on
// parent_id: SQLite cascades one level of a tree at a time, up to a depth
// far below that of a long conversation.
//
// Parts live in their own rows, ordered by seq, because they are the only
// part of a message whose shape varies. A part's ID and type, as
// message.ContentType names it, such as 'text', 'tool' or an extension's
// 'snapshot', are columns of their own, and data is a JSON object of its
// other fields, which the type decides: the tagged form message.PartJSON
// encodes, without "type" and "id". A part is stored with its message and
// does not change, so its times are its message's. The token usage of a
// reply is one of them, so messages holds no counts.
//
// Session and message times are RFC 3339 to whole seconds. The nanosecond
// form omits the fraction when it is zero, which makes values of differing
// width and stops the column sorting chronologically. Only sessions carries
// defaults, because only sessions is written by inserts that name some of
// its columns.
const migrationV1 = `
CREATE TABLE sessions (
	id           TEXT    PRIMARY KEY,
	project      INTEGER NOT NULL REFERENCES projects (id),
	title        TEXT    NOT NULL DEFAULT '',
	created_at   TEXT    NOT NULL,
	updated_at   TEXT    NOT NULL,
	head_id      TEXT,
	forward_id   TEXT,
	FOREIGN KEY (id, head_id) REFERENCES messages (session_id, id) DEFERRABLE INITIALLY DEFERRED,
	FOREIGN KEY (id, forward_id) REFERENCES messages (session_id, id) DEFERRABLE INITIALLY DEFERRED
);

CREATE INDEX sessions_project ON sessions (project, updated_at);

CREATE TABLE messages (
	seq        INTEGER PRIMARY KEY,
	session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
	id         TEXT NOT NULL,
	parent_id  TEXT,
	type       TEXT NOT NULL CHECK (type GLOB '[a-z]*' AND type NOT GLOB '*[^a-z0-9_]*'),
	role       TEXT NOT NULL CHECK (role IN ('agent', 'user', 'system')),
	model      TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE (session_id, id),
	FOREIGN KEY (session_id, parent_id) REFERENCES messages (session_id, id) DEFERRABLE INITIALLY DEFERRED
);

CREATE INDEX messages_parent ON messages (session_id, parent_id);

CREATE TABLE message_parts (
	seq     INTEGER PRIMARY KEY,
	message INTEGER NOT NULL REFERENCES messages (seq) ON DELETE CASCADE,
	id      TEXT    NOT NULL CHECK (id <> ''),
	type    TEXT    NOT NULL CHECK (type GLOB '[a-z]*' AND type NOT GLOB '*[^a-z0-9_]*'),
	data    TEXT    NOT NULL CHECK (json_type(data) = 'object'),
	UNIQUE (message, id)
);

CREATE INDEX message_parts_message ON message_parts (message, seq);
`
