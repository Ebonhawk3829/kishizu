-- kishizu schema.
--
-- Design notes that are load-bearing:
--   * group_offset is per (show, group), not per show. Groups disagree about
--     episode numbering within a single show.
--   * episode.state is a one-way latch; watched/deleted are terminal.
--
-- Release quality policy (resolution floor, codec rank, batch reject, dub
-- demotion, group order) is GLOBAL and hardcoded in internal/release/rules.go.
-- It is set in advance and never written by training; training calibrates the
-- parser only (per-group offsets and the vocabulary table below).

-- Schema versioning. Each migration step is recorded here; see migrate() in
-- store.go for how this is used.
CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER NOT NULL
);
INSERT OR IGNORE INTO schema_version (version) VALUES (0);

CREATE TABLE IF NOT EXISTS show (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    canonical_name TEXT    NOT NULL UNIQUE,
    source         TEXT    NOT NULL DEFAULT 'manual',  -- schedule | manual
    -- The schedule's authoritative next-episode point, from animeschedule.net.
    -- The ONLY stored air-date fact, written solely by the daily refresh.
    -- NULL when the show is not on the schedule.
    next_ep         INTEGER,
    next_airs_at    TEXT,
    schedule_fetched_at TEXT,
    -- The animeschedule.net slug, e.g. "re-zero-kara-hajimeru-isekai-seikatsu-4".
    -- An exact identity for the show on the schedule. When present the daily
    -- refresh matches on this instead of fuzzy-matching titles, which is a
    -- guess that fails whenever a show is on break, outside the ~1 week
    -- timetable window, or titled differently in romaji vs English.
    -- NULL when the show has no schedule page (films, unlisted shows).
    slug            TEXT,
    -- The first episode kishizu will consider, for a show added mid-season.
    -- The user is offered a choice: start from episode 1 and download the
    -- backlog, or start from the episode that next airs and ignore what has
    -- already been released. NULL (the default) reads as 1 — the whole season.
    -- It is a floor on the effective anchor, not a watched signal: episodes
    -- below it are never hunted and never shown, and it does not count as
    -- progress the user has consumed.
    start_ep        INTEGER,
    created_at     TEXT    NOT NULL DEFAULT (datetime('now'))
);
-- Two shows must never claim the same schedule page. Partial: films and
-- unlisted shows have no slug and are simply not indexed.
CREATE UNIQUE INDEX IF NOT EXISTS idx_show_slug ON show(slug) WHERE slug IS NOT NULL;

-- Vocabulary: the words release groups actually use, mapped to the canonical
-- values kishizu reasons about.
--
-- The parser knows a fixed word list, so a release written in an unexpected
-- vocabulary reads as nothing and cannot be ranked. Training supplies both
-- halves — the canonical value and the token that meant it — and the pair is
-- recorded here. One correction makes every future release using that token
-- readable, for every group and every show.
CREATE TABLE IF NOT EXISTS vocabulary (
    kind      TEXT NOT NULL, -- resolution | codec | source | service | audio
    token     TEXT NOT NULL, -- as written in the title, e.g. "AVC"
    canonical TEXT NOT NULL, -- what kishizu calls it, e.g. "h.264"
    PRIMARY KEY (kind, token)
);

CREATE TABLE IF NOT EXISTS alias (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    show_id INTEGER NOT NULL REFERENCES show(id) ON DELETE CASCADE,
    name    TEXT    NOT NULL,
    -- Where this alias came from. Provenance matters because aliases arrive
    -- from three places and they are not equivalent:
    --   manual   - typed by the user
    --   schedule - the animeschedule show page (romaji/english/japanese/synonyms)
    --   training - extracted from a release title during a training run
    -- Abbreviations from the schedule are stored as source 'abbreviation':
    -- too short to match on safely, but useful as a Nyaa feed query.
    source  TEXT    NOT NULL DEFAULT 'manual',
    UNIQUE (show_id, name)
);
CREATE INDEX IF NOT EXISTS idx_alias_show ON alias(show_id);

-- Per-group episode offset. "(none)" is the key used when a release has no
-- bracketed group prefix.
CREATE TABLE IF NOT EXISTS group_offset (
    show_id      INTEGER NOT NULL REFERENCES show(id) ON DELETE CASCADE,
    group_name   TEXT    NOT NULL,
    offset_value INTEGER NOT NULL,
    learned_from TEXT,
    PRIMARY KEY (show_id, group_name)
);

CREATE TABLE IF NOT EXISTS episode (
    show_id       INTEGER NOT NULL REFERENCES show(id) ON DELETE CASCADE,
    number        INTEGER NOT NULL,   -- LOCAL episode number
    state         TEXT    NOT NULL DEFAULT 'wanted',
    infohash      TEXT,
    release_title TEXT,
    file_path     TEXT,
    downloaded_at TEXT,
    watched_at    TEXT,
    exposed_at    TEXT,
    PRIMARY KEY (show_id, number)
);
CREATE INDEX IF NOT EXISTS idx_episode_state ON episode(state);

-- Air times the schedule has published, one row per (show, episode).
--
-- The site's countdown names only the NEXT episode, so as the season runs the
-- refresh sees each episode's slot exactly once — the day it becomes "next".
-- Recording each sighting builds the per-episode history that the countdown
-- alone cannot answer later: when the watch gate anchors kishizu behind the
-- site's cursor (the user is still watching ep2 while the site advertises
-- ep5), the cached slot gives that older episode a real air time and a real
-- hunting window instead of a guess.
--
-- A watch or delete signal clears the episode's row: consumed episodes have
-- no future, and keeping their slots would grow the table forever.
--
-- The refresh writes here; nothing else does. A row is a fact the site
-- published, never an inference.
CREATE TABLE IF NOT EXISTS air_cache (
    show_id  INTEGER NOT NULL REFERENCES show(id) ON DELETE CASCADE,
    episode  INTEGER NOT NULL,
    airs_at  TEXT    NOT NULL,
    PRIMARY KEY (show_id, episode)
);

-- Every infohash we have ever acted on, so a release that reappears after its
-- episode row is gone is still recognised as seen.
--
-- origin records WHO acted on it, because the two consumers ask different
-- questions and must never read each other's rows:
--
--   grab   — the listener downloaded it. The listener skips these (never
--            re-grab), and training skips them too (nothing new to learn).
--   train  — training confirmed it. Training skips these (do not re-offer),
--            but the listener MUST NOT: a confirmed release is exactly the
--            one that should be grabbed.
--   adopt  — a finished-season adoption downloaded it. Skipped like grab.
CREATE TABLE IF NOT EXISTS seen (
    infohash  TEXT PRIMARY KEY,
    show_id   INTEGER,
    episode   INTEGER,
    origin    TEXT NOT NULL DEFAULT 'grab',
    seen_at   TEXT NOT NULL DEFAULT (datetime('now'))
);

-- User preferences: how the UI behaves, as opposed to how the deployment is
-- configured.
--
-- The distinction matters. Deployment config (library path, downloader,
-- indexer) belongs in the YAML file, because an operator edits it by hand and
-- it differs per installation. A display preference belongs here, because the
-- UI writes it, it is per-user rather than per-deployment, and writing it to
-- the config file meant the UI had to read-modify-write a file the operator
-- also edits — with no locking, so a toggle could lose a concurrent edit.
CREATE TABLE IF NOT EXISTS preference (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- Sequels the user has been told about, by animeschedule slug. Each is
-- mentioned once. Deliberately not tied to a show row: it has to outlive
-- deleting the finished season, and deleting the sequel itself.
CREATE TABLE IF NOT EXISTS sequel_alert (
    slug       TEXT PRIMARY KEY,
    alerted_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- The decision record: what kishizu saw and why it did or did not act, kept
-- for seven days. It exists so "why didn't it download?" has an answer that
-- comes from what happened rather than from guesswork. Nothing reads it to
-- make a decision; it is written alongside the decisions and pruned daily.
--
-- One row per (show, kind, subject), updated in place: a release seen on
-- every 3-minute poll is one row with a count, not 480 rows a day.
--   kind 'release' - subject is the infohash; outcome grab|skip and the reason
--   kind 'search'  - subject is the query sent to the indexer; detail is the
--                    result count or the error
--   kind 'show'    - subject is a short key; a show-level fact such as
--                    "not polled: untrained"
CREATE TABLE IF NOT EXISTS journal (
    show_id   INTEGER NOT NULL,
    kind      TEXT    NOT NULL,
    subject   TEXT    NOT NULL,
    title     TEXT,
    episode   INTEGER,
    outcome   TEXT,
    detail    TEXT,
    times     INTEGER NOT NULL DEFAULT 1,
    first_at  TEXT    NOT NULL DEFAULT (datetime('now')),
    last_at   TEXT    NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (show_id, kind, subject)
);
CREATE INDEX IF NOT EXISTS idx_journal_last ON journal(last_at);
