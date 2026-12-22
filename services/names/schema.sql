CREATE TABLE IF NOT EXISTS names (
  name TEXT PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,
  who TEXT NOT NULL,
  created INTEGER NOT NULL,
  last_used INTEGER,
  day INTEGER,
  writes INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS names_created ON names (created);
CREATE INDEX IF NOT EXISTS names_who ON names (who);
CREATE TABLE IF NOT EXISTS records (
  record_id TEXT PRIMARY KEY,
  name TEXT NOT NULL REFERENCES names (name),
  host TEXT NOT NULL,
  created INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS records_name ON records (name, host);
CREATE TABLE IF NOT EXISTS certs (
  id TEXT PRIMARY KEY,
  who TEXT NOT NULL,
  day INTEGER NOT NULL,
  created INTEGER NOT NULL,
  order_url TEXT,
  published INTEGER,
  chain TEXT,
  failed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS certs_day ON certs (day);
CREATE INDEX IF NOT EXISTS certs_who ON certs (who);
CREATE TABLE IF NOT EXISTS txt (
  record_id TEXT PRIMARY KEY,
  cert TEXT NOT NULL,
  created INTEGER NOT NULL
);
