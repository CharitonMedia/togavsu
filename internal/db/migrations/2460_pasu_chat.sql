-- +goose Up
-- Pasu native chat (PASU-06). Conversations hold the owner's private draft and an
-- explicit visibility switch; shares grant named colleagues read access to one
-- conversation. Messages keep the exact route a send used, as plain text, so a
-- historical send never changes when the connection catalog moves on.
CREATE TABLE pasu_chat_conversations (
  id TEXT PRIMARY KEY,
  owner_id TEXT NOT NULL REFERENCES users (id),
  matter_id TEXT REFERENCES matters (id),
  visibility TEXT NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'shared')),
  draft_text TEXT NOT NULL DEFAULT '',
  draft_connection_id TEXT,
  draft_model TEXT,
  draft_effort TEXT,
  version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL
);
CREATE INDEX pasu_chat_conversations_owner ON pasu_chat_conversations (owner_id, id);
CREATE INDEX pasu_chat_conversations_matter ON pasu_chat_conversations (matter_id, id);

CREATE TABLE pasu_chat_shares (
  id TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES pasu_chat_conversations (id),
  user_id TEXT NOT NULL REFERENCES users (id),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  UNIQUE (conversation_id, user_id)
);
CREATE INDEX pasu_chat_shares_user ON pasu_chat_shares (user_id, id);

CREATE TABLE pasu_chat_messages (
  id TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES pasu_chat_conversations (id),
  seq BIGINT NOT NULL CHECK (seq > 0),
  role TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
  body TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'complete' CHECK (state IN ('pending', 'complete', 'failed', 'cancelled')),
  retry_of TEXT REFERENCES pasu_chat_messages (id),
  -- The route a send actually used, recorded at send time and never re-resolved.
  connection_id TEXT,
  connection_revision BIGINT CHECK (connection_revision > 0),
  model TEXT,
  effort TEXT,
  provider TEXT,
  marker TEXT,
  UNIQUE (conversation_id, seq),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL
);
CREATE INDEX pasu_chat_messages_conversation ON pasu_chat_messages (conversation_id, seq);

-- pasu_chat_attachments records each message's file references. The file and
-- version ids are verified against the files store at send time (no foreign
-- key, following the repo's module-owned-table convention); a send that
-- references a file the actor cannot read is refused, so a reference can never
-- drag content into a conversation.
CREATE TABLE pasu_chat_attachments (
  id TEXT PRIMARY KEY,
  message_id TEXT NOT NULL REFERENCES pasu_chat_messages (id),
  file_id TEXT NOT NULL,
  version_id TEXT NOT NULL,
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  UNIQUE (message_id, file_id, version_id)
);
CREATE INDEX pasu_chat_attachments_message ON pasu_chat_attachments (message_id);

CREATE TABLE pasu_chat_filings (
  id TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES pasu_chat_conversations (id),
  file_id TEXT NOT NULL,
  version_id TEXT NOT NULL,
  destination TEXT NOT NULL CHECK (destination IN ('matter', 'office')),
  matter_id TEXT REFERENCES matters (id),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  CHECK ((destination = 'matter') = (matter_id IS NOT NULL))
);
CREATE INDEX pasu_chat_filings_conversation ON pasu_chat_filings (conversation_id, id);

CREATE TABLE pasu_chat_task_links (
  id TEXT PRIMARY KEY,
  conversation_id TEXT NOT NULL REFERENCES pasu_chat_conversations (id),
  task_id TEXT NOT NULL REFERENCES pasu_tasks (id),
  created_by TEXT NOT NULL REFERENCES users (id),
  created_at BIGINT NOT NULL,
  updated_at BIGINT NOT NULL,
  UNIQUE (conversation_id, task_id)
);
CREATE INDEX pasu_chat_task_links_task ON pasu_chat_task_links (task_id, id);

-- +goose Down
-- Empty schema rollback is safe during a failed install. A running firm must
-- preserve existing chat records and use the separately verified snapshot procedure.
LOCK TABLE pasu_chat_conversations, pasu_chat_shares, pasu_chat_messages, pasu_chat_attachments, pasu_chat_filings, pasu_chat_task_links IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pasu_chat_conversations) OR EXISTS (SELECT 1 FROM pasu_chat_shares) OR EXISTS (SELECT 1 FROM pasu_chat_messages) OR EXISTS (SELECT 1 FROM pasu_chat_attachments) OR EXISTS (SELECT 1 FROM pasu_chat_filings) OR EXISTS (SELECT 1 FROM pasu_chat_task_links) THEN
    RAISE EXCEPTION 'cannot roll back Pasu chat with existing records';
  END IF;
END;
$$;
-- +goose StatementEnd
DROP TABLE pasu_chat_task_links;
DROP TABLE pasu_chat_filings;
DROP TABLE pasu_chat_attachments;
DROP TABLE pasu_chat_messages;
DROP TABLE pasu_chat_shares;
DROP TABLE pasu_chat_conversations;
