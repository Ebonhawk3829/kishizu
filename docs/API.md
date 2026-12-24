# kishizu HTTP API

The web UI is a client of this API. Anything the UI can do, you can do with
`curl`.

**There is no authentication.** Anyone who can reach the port has full control.
Bind to localhost or a private network — see [SECURITY.md](../SECURITY.md).

Base URL is wherever you started `-serve`, e.g. `http://127.0.0.1:8098`.

Errors come back as JSON with an `error` field and an appropriate status code.

---

## Health

### `GET /healthz`

Liveness. Deliberately shallow — it does not touch the database or the network,
so a slow upstream cannot mark a correctly-running container unhealthy.

```json
{"status":"ok","version":"v1.3.6"}
```

---

## Shows

### `GET /shows`

Every tracked show.

```json
[
  {
    "id": 1,
    "name": "Tomb Raider King",
    "page_url": "https://animeschedule.net/anime/dogul-wang",
    "next": 10,
    "aliases": ["Dogul Wang"],
    "offsets": {"VARYG": 0},
    "trained": true,
    "adopted": false,
    "image_url": "/art/abc123.jpg",
    "next_schedule": {"episode": 10, "airs_at": "...", "status": "aired"},
    "state": "hunting",
    "needs_attention": false,
    "downloaded": 2,
    "watched": 7,
    "deleted": 0
  }
]
```

`page_url` is the show's animeschedule page, absent for a show without one.

`state` is one of: `upcoming`, `needs training`, `hunting`, `downloading`,
`ready to watch`, `missing`, `no release found`, `up-to-date`, `complete`.

`adopted` is true for a season taken from releases.moe. Such a show is never
trained and never polled, so the UI suppresses training for it.

`next_schedule` is the show's anchor: the next unaired episode and its air
time, exactly as animeschedule.net's countdown publishes it. It is the only
air-date fact kishizu stores, written by the daily refresh. `status` is
`"aired"` once the time has passed without a download confirming the episode,
otherwise `"upcoming"`. It is absent for shows with no schedule page.

### `POST /api/shows`

Add a show. `name` is an animeschedule.net URL. The browse modal builds the
show's page URL from its slug and sends the same shape, so both paths are one.
The URL carries the slug, an exact identity, and the page carries the cover art
and every alternative name.

```json
{"name":"https://animeschedule.net/anime/re-zero-kara-hajimeru-isekai-seikatsu-4"}
```

Adding a show that is already tracked succeeds and changes nothing; the
response then carries `"already": true`.

An `aliases` array is accepted for compatibility with older clients but
ignored: the schedule page is the alias source, and it fills in every
alternative name on add. To force an alias the schedule does not know, list
the show under `shows:` in the config file and run `-seed`.

`start` is the mid-season backfill choice:

| Value | Effect |
|---|---|
| `"first"` (default) | Backfill from episode 1 — the whole season is in play. |
| `"next"` | Start at the episode that next airs, ignoring the already-released backlog. |

```json
{"name":"https://animeschedule.net/anime/overgeared","start":"next"}
```

The choice only bites for a show with episodes already out; for anything else
both values are the same. `"next"` records a floor on the effective anchor, so
the skipped episodes are never hunted and never rendered as consumed. The
response echoes the floor as `start_ep` (`0` when unset).

### `POST /api/shows/preview`

Resolve a show's page without adding it, so a client can offer the backfill
choice before anything is created. Same `name` input as add.

```json
{"name":"https://animeschedule.net/anime/overgeared"}
```

```json
{"name":"Overgeared","slug":"overgeared","image_url":"...",
 "next_episode":6,"episodes":12,"status":"Ongoing"}
```

`next_episode` is the episode that next airs; `next_episode > 1` means episodes
have already been released. A failure here is not authoritative — it is the
same lookup add performs.

### `POST /api/shows/{id}/rename`

```json
{"name":"Isekai Munchkin"}
```

Changes the show's name, which is also the name of its folder. The old name is
kept as an alias, so searching and matching are unaffected. Refused with `409`
once an episode has been downloaded, or when another show would use the same
folder, and with `400` for an empty name or one over 100 characters.

### `DELETE /api/shows`

```json
{"id":1}
```

Removes the show with its aliases, offsets, episodes and dedupe entries. Files
on disk are left alone unless `delete_files` is set:

```json
{"id":1,"delete_files":true}
```

That also deletes every episode file recorded for the show. It requires
`server.library` to be configured; without it the request is refused with
`400` and the show is kept. Deletion is best effort: a file that cannot be
removed is reported in `files_failed` and the show is still removed. The
response reports `files_deleted`.

---

## Watch signal

### `POST /api/watched`

Mark one episode watched. This is the endpoint a media player posts to.

Two ways to identify the episode:

```json
{"path":"/anywhere/Tomb Raider King - E09.mkv"}
```

```json
{"show_id":1,"episode":9}
```

The first resolves the **base name** by exact match against the paths kishizu
recorded when filing the download, so the client's directory layout does not
matter — only the filename. A filename kishizu does not recognise is refused
(422): there is nothing to infer. The second is explicit and takes precedence.

Marking watched also sweeps: files for watched episodes are deleted per the
delete policy (`immediate` by default; `after` respects the delay; `off`
deletes nothing).

### `POST /api/watched/verify`

Report whether an episode is marked watched, without changing anything.

```json
{"path":"/anywhere/Tomb Raider King - E09.mkv"}
```

```json
{"show_id":1,"episode":9}
```

```json
{"show_id":1,"episode":9,"state":"watched","watched":true}
```

A player uses this to settle a signal whose outcome it could not observe: the
request may have reached the server even though the response never came back.
Reading the state answers definitively, so a signal that landed can be dropped
and only one that did not is retried.

Matching is identical to `/api/watched`, so any path that can be marked can
also be verified. An unmatched path returns 422.

### `POST /api/watched-up-to`

Mark everything up to an episode watched.

```json
{"show_id":1,"up_to":9,"force":false}
```

`force` overrides the in-flight guard, for a download that got stuck and will
never complete.

### `POST /api/webhook`

Watch events from media servers: Jellyfin, Plex and Emby. Same effect as
`/api/watched`, translated from each server's payload shape.

Jellyfin and Emby post JSON:

```json
{"Event":"item.markplayed","Item":{"SeriesName":"Tomb Raider King","IndexNumber":9}}
```

Plex posts `multipart/form-data` with a `payload` field holding JSON:

```json
{"event":"media.scrobble","Metadata":{"grandparentTitle":"Tomb Raider King","index":9}}
```

A plain hand-written POST also works:

```json
{"show":"Tomb Raider King","episode":9}
```

Show names match canonical names and aliases, case-insensitively. Events that
are not watch completions (playback started, paused, …) are answered 200 with
`{"marked":false}` rather than an error. An unknown show or an unusable
payload is answered 422 — nothing is guessed.

Point the media server's webhook at `http://<kishizu-host>:8098/api/webhook`.
In Jellyfin/Emby the plugin is "Webhook"; in Plex it is "Webhooks" under
Settings → Extras. Note kishizu has no authentication, so only expose the
port on a network you trust.

---

## Episode state

### `POST /api/set-state`

Force an episode into a state, for episodes obtained outside kishizu.

```json
{"show_id":1,"episode":9,"state":"downloaded","path":""}
```

Allowed: `wanted`, `downloading`, `downloaded`, `blocked`. Use `/api/watched`
for watched. Refuses to move a terminal episode (watched/deleted) backwards —
that would resurrect something already consumed.

### `POST /api/unlatch`

Reset an episode to `wanted` so it can be re-grabbed. The seen-infohash check
means the next grab skips the release you already have and takes the next best
one. Works on a stuck download too. The reply carries the resulting state: a
blocked episode stays `blocked`.

```json
{"show_id":1,"episode":9}
```

---

## Training

Training teaches the per-group episode offsets and the title vocabulary,
including audio-track markers such as an unusual spelling for an English dub.
A show is not polled until it has at least one offset.

| Endpoint | Purpose |
|---|---|
| `POST /api/train/start` | Begin a session for a show |
| `GET /api/train/state` | Current session state |
| `POST /api/train/inspect` | Parse one title into attributes |
| `POST /api/train/grade` | Record a correction |
| `POST /api/train/accept-all` | Accept the proposed parses |
| `POST /api/train/commit` | Save, then re-verify against the live feed |
| `POST /api/train/reset` | Clear a show's offsets |
| `POST /api/train/vocab` | Teach a token's meaning |

---

## Adopting a finished season

### `POST /api/adopt/preview`

```json
{"url":"https://releases.moe/112124/"}
```

Returns the release, every file in it, and a proposed episode number per file.

### `POST /api/adopt`

```json
{"url":"https://releases.moe/112124/","title":"DanMachi III","info_hash":"...",
 "files":[{"name":"01.mkv","include":true,"episode":1}]}
```

**The whole release is downloaded.** A magnet link carries no file list, so
`include` decides which files become *episodes*, not which files arrive. Files
you leave out are downloaded with the pack and then removed once the torrent
completes, if `prune_unselected` is enabled.

---

## Browsing

### `GET /api/timetable`

The seasonal timetable, from a cached snapshot.

| Query | Effect |
|---|---|
| `q` | Filter by title or slug substring |
| `refresh=1` | Force a re-fetch, ignoring the cache |

```json
{"fetched":"...","count":2,
 "entries":[{"slug":"...","title":"...","image":"...","airs_at":"...","tracked":false}]}
```

`tracked` marks shows you already follow. Returns 501 when no cache is
configured.

---

## Configuration

### `GET /api/config`

The effective configuration, with secrets masked. Also returns the available
choices for each enum.

### `POST /api/config`

Write the configuration back to the file. Send the same shape you got from GET.

Secrets: a masked or empty value means **preserve the existing one**, not clear
it. The UI never displays a credential, so it cannot send one back.

Returns `restart_required: true` — paths and the downloader are captured at
startup.

---

## Stats and diagnostics

### `GET /api/summary`

Shaped for a dashboard widget.

```json
{"status":"3 to watch","ready":3,"downloading":1,"hunting":2,"missing":0,
 "upToDate":false,"next":{"show":"...","episode":18,"airs_at":"..."},
 "version":"v1.3.6","downloader_url":"http://transmission:9091/transmission/rpc"}
```

`downloader_url` is the torrent client's web address, for linking a user to
the client's own UI when a download needs manual attention. Empty when the
client has no web UI.

### `GET /api/stats`

Per-show counts: `downloading`, `downloaded`, `watched`, `deleted`.

### `GET /api/schedule`

Every show's anchor inside a time window, sorted by air time — the "what airs
this week" view. The window defaults to now → now+7d; `from` and `to` override
it as RFC3339 timestamps.

```json
{"from":"...","to":"...","count":2,
 "episodes":[{"show":"...","episode":8,"airs_at":"...","state":"up-to-date"}]}
```

One entry per show at most: the anchor is the only air-date fact that exists,
so a show contributes nothing when its anchor is missing, outside the window,
or already watched.

### `GET /api/debug` / `POST /api/debug`

Read or toggle verbose logging at runtime, without a restart. Debug mode logs
every decision with its reason — this is what you want when a release is not
being grabbed.
