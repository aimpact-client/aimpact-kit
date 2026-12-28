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
  name TEXT NOT NULL
);

-- What somebody above opened to a member. It counts only while everybody in
-- between can read the queue too, which is what `readable` works out.
CREATE TABLE grants (
  member_id TEXT NOT NULL REFERENCES members(id),
  queue_id TEXT NOT NULL REFERENCES queues(id),
  PRIMARY KEY (member_id, queue_id)
) WITHOUT ROWID;

CREATE TABLE threads (
  id TEXT PRIMARY KEY,
  queue_id TEXT NOT NULL REFERENCES queues(id),
  sender TEXT NOT NULL,
  subject TEXT NOT NULL,
  body TEXT NOT NULL,
  draft TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 0, -- of the draft
  received_at INTEGER NOT NULL
);
CREATE INDEX threads_by_queue ON threads (queue_id, received_at);

-- Who did what. No route returns it yet: it names people above the reader.
CREATE TABLE log (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL DEFAULT (unixepoch()),
  member_id TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL
);

-- The queues each member can read. The owner reads all of them, and anybody
-- else no more than their parent, so taking a queue from a manager takes it
-- from everybody below as well.
CREATE VIEW readable (member_id, queue_id) AS
WITH RECURSIVE r (member_id, queue_id) AS (
  SELECT m.id, q.id FROM members m JOIN queues q WHERE m.parent_id IS NULL
  UNION
  SELECT m.id, r.queue_id
  FROM r
  JOIN members m ON m.parent_id = r.member_id
  JOIN grants g ON g.member_id = m.id AND g.queue_id = r.queue_id
)
SELECT member_id, queue_id FROM r;

-- Everybody below each member, at any depth, without the member.
CREATE VIEW below (member_id, id) AS
WITH RECURSIVE b (member_id, id) AS (
  SELECT parent_id, id FROM members WHERE parent_id IS NOT NULL
  UNION
  SELECT b.member_id, m.id FROM b JOIN members m ON m.parent_id = b.id
)
SELECT member_id, id FROM b;
