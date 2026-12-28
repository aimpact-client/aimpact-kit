-- Everybody in the company, as a tree. The owner is the one without a parent.
CREATE TABLE members (
  id TEXT PRIMARY KEY,
  email TEXT NOT NULL UNIQUE COLLATE NOCASE,
  name TEXT NOT NULL,
  parent_id TEXT REFERENCES members(id),
  manages INTEGER NOT NULL DEFAULT 0 CHECK (manages IN (0, 1)), -- may add members below
  -- The Client ID of the Access service token that the admin's computer signs in
  -- with while nobody is at it. Its secret stays on that computer. Such a token
  -- does not run out, so only the owner has one.
  token_id TEXT UNIQUE CHECK (token_id IS NULL OR parent_id IS NULL)
);
CREATE UNIQUE INDEX one_owner ON members (parent_id IS NULL) WHERE parent_id IS NULL;
CREATE INDEX members_by_parent ON members (parent_id);

-- A queue is the unit in which access is given: a shop, a team, a kind of mail.
CREATE TABLE queues (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  -- Goes up with every change to the queue's mail, so that a client can ask
  -- whether anything is new without reading the mail. One count for the whole
  -- company would tell a member that something moved where they cannot look.
  rev INTEGER NOT NULL DEFAULT 0
);

-- What somebody above opened to a member. It counts only while everybody in
-- between can read the queue too: see `readable` in src/hub.ts.
CREATE TABLE grants (
  member_id TEXT NOT NULL REFERENCES members(id),
  queue_id TEXT NOT NULL REFERENCES queues(id),
  PRIMARY KEY (member_id, queue_id)
) WITHOUT ROWID;

-- The company's Gmail mailbox, which the admin's computer reads. There is one:
-- Gmail's ids are its own to each mailbox, and an answer has to go back to the
-- mailbox that the question came to.
CREATE TABLE mailbox (
  one INTEGER PRIMARY KEY DEFAULT 1 CHECK (one = 1),
  address TEXT NOT NULL COLLATE NOCASE,
  queue_id TEXT NOT NULL REFERENCES queues(id), -- where new conversations go
  history_id TEXT NOT NULL, -- all of Gmail's changes up to this one are here
  synced_at INTEGER NOT NULL -- in seconds, the last time that nothing was left to read
);

-- A customer's conversation with what the AI made of it, which is NULL until
-- the AI has read it. What follows from its messages is in the view
-- `conversations`.
CREATE TABLE threads (
  id TEXT PRIMARY KEY,
  queue_id TEXT NOT NULL REFERENCES queues(id),
  subject TEXT NOT NULL,
  intent TEXT,
  need TEXT,
  mood TEXT CHECK (mood IN ('calm', 'urgent', 'upset')),
  chosen INTEGER, -- the reply somebody last worked on
  closed_at INTEGER -- in seconds
);
CREATE INDEX threads_not_closed ON threads (queue_id) WHERE closed_at IS NULL; -- all that a list reads

-- The mail of a conversation, both ways. The id is Gmail's, so that reading the
-- same mail again adds nothing.
CREATE TABLE messages (
  id TEXT PRIMARY KEY,
  thread_id TEXT NOT NULL REFERENCES threads(id),
  from_shop INTEGER NOT NULL CHECK (from_shop IN (0, 1)),
  from_name TEXT NOT NULL,
  from_address TEXT NOT NULL,
  reply_to TEXT NOT NULL, -- where a reply goes, which may differ from the sender
  body TEXT NOT NULL,
  sent_at INTEGER NOT NULL -- in seconds
);
CREATE INDEX messages_in_order ON messages (thread_id, sent_at, id);

-- A confirmed answer on its way to Gmail. There is one for each customer's
-- message, named by it, so that trying again finds the same one. The admin's
-- computer writes only those of conversations that are 'queued': one left behind
-- by a later message answers what is no longer the question.
CREATE TABLE gmail_drafts (
  message_id TEXT PRIMARY KEY REFERENCES messages(id), -- what it answers
  text TEXT NOT NULL, -- as somebody confirmed it
  draft TEXT, -- Gmail's id of the message in the draft, which is another one after every change
  done_at INTEGER, -- in seconds
  CHECK (done_at IS NULL OR draft IS NOT NULL)
);
CREATE INDEX gmail_drafts_waiting ON gmail_drafts (message_id) WHERE done_at IS NULL; -- all that the admin's computer asks for

-- The directions an answer can take, each with its draft. Clients name one by
-- its place, so `n` counts from 0 without gaps. The direction is empty for the
-- one that people write by themselves.
CREATE TABLE replies (
  thread_id TEXT NOT NULL REFERENCES threads(id),
  n INTEGER NOT NULL,
  direction TEXT NOT NULL,
  draft TEXT NOT NULL,
  -- Goes up with every new draft, the AI's too, and never back: clients take a
  -- lower one for an old answer.
  version INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (thread_id, n)
) WITHOUT ROWID;

-- Conversations as clients see them. The state is worked out and not stored, so
-- that another message from the customer opens an answered one by itself.
CREATE VIEW conversations AS
SELECT t.id, t.queue_id, t.subject, t.intent, t.need, t.mood, t.chosen, t.closed_at,
  c.id AS asks, c.from_name AS sender, c.reply_to, c.sent_at AS last_at,
  -- What the customer waits for came with the first message since the shop's last.
  coalesce((
    SELECT min(w.sent_at) FROM messages w
    WHERE w.thread_id = t.id AND w.from_shop = 0 AND NOT EXISTS (
      SELECT 1 FROM messages s WHERE s.thread_id = t.id AND s.from_shop = 1 AND (s.sent_at, s.id) > (w.sent_at, w.id))
  ), c.sent_at) AS received_at,
  CASE
    WHEN t.closed_at IS NOT NULL THEN 'closed'
    WHEN (SELECT from_shop FROM messages WHERE thread_id = t.id ORDER BY sent_at DESC, id DESC LIMIT 1) = 1 THEN 'answered'
    WHEN g.message_id IS NULL THEN 'open'
    WHEN g.done_at IS NULL THEN 'queued'
    ELSE 'drafted'
  END AS state
FROM threads t
JOIN messages c ON c.id = (SELECT id FROM messages WHERE thread_id = t.id AND from_shop = 0 ORDER BY sent_at DESC, id DESC LIMIT 1)
LEFT JOIN gmail_drafts g ON g.message_id = c.id;

CREATE TRIGGER thread_added AFTER INSERT ON threads
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = new.queue_id; END;
CREATE TRIGGER thread_changed AFTER UPDATE ON threads
BEGIN UPDATE queues SET rev = rev + 1 WHERE id IN (old.queue_id, new.queue_id); END;
CREATE TRIGGER thread_removed AFTER DELETE ON threads
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = old.queue_id; END;

CREATE TRIGGER reply_added AFTER INSERT ON replies
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = (SELECT queue_id FROM threads WHERE id = new.thread_id); END;
CREATE TRIGGER reply_changed AFTER UPDATE ON replies
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = (SELECT queue_id FROM threads WHERE id = new.thread_id); END;
-- Through its thread. A customer who writes again opens a closed one.
CREATE TRIGGER message_added AFTER INSERT ON messages
BEGIN UPDATE threads SET closed_at = CASE new.from_shop WHEN 1 THEN closed_at END WHERE id = new.thread_id; END;
-- Once the shop has answered, what was drafted for that question is used up.
CREATE TRIGGER shop_answered AFTER INSERT ON messages
WHEN new.from_shop = 1 AND NOT EXISTS (
  SELECT 1 FROM messages WHERE thread_id = new.thread_id AND from_shop = 0 AND (sent_at, id) > (new.sent_at, new.id))
BEGIN UPDATE replies SET draft = '', version = version + 1 WHERE thread_id = new.thread_id AND draft <> ''; END;
CREATE TRIGGER message_changed AFTER UPDATE ON messages
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = (SELECT queue_id FROM threads WHERE id = new.thread_id); END;
CREATE TRIGGER gmail_draft_added AFTER INSERT ON gmail_drafts
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = (SELECT t.queue_id FROM messages m JOIN threads t ON t.id = m.thread_id WHERE m.id = new.message_id); END;
CREATE TRIGGER gmail_draft_changed AFTER UPDATE ON gmail_drafts
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = (SELECT t.queue_id FROM messages m JOIN threads t ON t.id = m.thread_id WHERE m.id = new.message_id); END;
CREATE TRIGGER gmail_draft_removed AFTER DELETE ON gmail_drafts
BEGIN UPDATE queues SET rev = rev + 1 WHERE id = (SELECT t.queue_id FROM messages m JOIN threads t ON t.id = m.thread_id WHERE m.id = old.message_id); END;

-- Who did what. No route returns it yet: it names people above the reader.
CREATE TABLE log (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL DEFAULT (unixepoch()),
  member_id TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL
);

-- Everybody below each member, at any depth, without the member.
CREATE VIEW below (member_id, id) AS
WITH RECURSIVE b (member_id, id) AS (
  SELECT parent_id, id FROM members WHERE parent_id IS NOT NULL
  UNION
  SELECT b.member_id, m.id FROM b JOIN members m ON m.parent_id = b.id
)
SELECT member_id, id FROM b;
