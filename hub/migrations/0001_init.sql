-- Everybody in the company, as a tree. The owner is the one without a parent.
CREATE TABLE members (
  id TEXT PRIMARY KEY,
  email TEXT NOT NULL UNIQUE COLLATE NOCASE,
  name TEXT NOT NULL,
  parent_id TEXT REFERENCES members(id),
  manages INTEGER NOT NULL DEFAULT 0 CHECK (manages IN (0, 1)) -- may add members below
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
-- between can read the queue too: see `readable` in src/index.ts.
CREATE TABLE grants (
  member_id TEXT NOT NULL REFERENCES members(id),
  queue_id TEXT NOT NULL REFERENCES queues(id),
  PRIMARY KEY (member_id, queue_id)
) WITHOUT ROWID;

-- A customer's conversation with what the AI made of it.
CREATE TABLE threads (
  id TEXT PRIMARY KEY,
  queue_id TEXT NOT NULL REFERENCES queues(id),
  sender TEXT NOT NULL,
  reply_to TEXT NOT NULL, -- where a reply goes, which may differ from the sender
  subject TEXT NOT NULL,
  intent TEXT NOT NULL,
  need TEXT NOT NULL,
  mood TEXT NOT NULL CHECK (mood IN ('calm', 'urgent', 'upset')),
  body TEXT NOT NULL,
  received_at INTEGER NOT NULL, -- in seconds
  drafted INTEGER NOT NULL DEFAULT 0 CHECK (drafted IN (0, 1)), -- a draft waits in Gmail
  chosen INTEGER -- the reply somebody last worked on
);
CREATE INDEX threads_by_queue ON threads (queue_id, received_at);

-- The directions an answer can take, each with its draft. Clients name one by
-- its place, so `n` counts from 0 without gaps.
CREATE TABLE replies (
  thread_id TEXT NOT NULL REFERENCES threads(id),
  n INTEGER NOT NULL,
  direction TEXT NOT NULL,
  draft TEXT NOT NULL,
  version INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (thread_id, n)
) WITHOUT ROWID;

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
