Before: the first sync writes every started or finished Audible book to Hardcover. Audible's finish time, which is often when a book was marked finished rather than when it was heard, can close a newer read, for example one opened in Audiobookshelf. A drop then a small rise in progress can open a reread. Books shared into the library from another Audible account are never detected, because `origin_type` isn't decoded, so the "Confirm shared books" mode never holds anything. Books shared with a child's kids profile sync as the account holder's reading. The web UI also accepts writes from any site's page, the shared Hardcover client races, and SQLite can fail with "database is locked".

After: the sync publishes what Audible shows happened, dated by when the listening happened. It holds anything whose order it can't prove, and asks before syncing the books you tick.

## What changes for a user

### Start date for the first sync
- A new `SYNC_START_DATE=YYYY-MM-DD` setting. A book seen for the first time is written only if it was listened to or finished on or after that date. Older books are recorded as a baseline without a write.
- New installs save their install day as the start date, so the first sync writes only new activity. Installs that synced before this change keep syncing all history unless the setting is added.
- Moving the date earlier later imports the baselined books once, from the activity recorded for them.

### Dates that match the listening
- A book heard to 95% or more and marked finished later is dated by its last listen, not the mark. This covers listening to about 99%, then marking the book finished days or weeks later.
- A book at 95% or more with a finish time counts as finished, even when Audible reports it unfinished.

### Order checks before closing a read
- An open read, whether Currently Reading or a tracked re-listen, is closed only if it started on or before the completion.
- A read with no start date, a completion with no date, or a read that started later is held for a person. This applies whichever app opened the read, so an old Audible finish can't close a read opened in Audiobookshelf.
- A completion Hardcover already has, within a day, is left alone.

### Rereads need real evidence
- A finished book opens a new read only after a start from the beginning was seen, and progress then passes 10%. A start from the beginning means back under 10%, listened to after the last completion.
- A newer finish time alone never opens a read. Neither does progress on a finished book without that start, or a seek back and forth. Those books are held.

### Ask me before syncing
The Preferences radio buttons ("Which books to sync") become tick boxes. Ticked books wait on the Review page until you choose Sync or Not wanted, and everything else syncs:
- **Books shared from another Audible account:** ticked by default. This now works. `origin_type` wasn't decoded, so `Shared` was always false.
- **Books shared with a kids profile:** unticked by default. These books show a Kids profile badge on the Review page.
- **Every new book.**

An older "Skip shared books" choice is kept until a box that replaces it is ticked. Books already synced keep syncing, and nothing is removed from Hardcover.

### Safety
- **Cross-origin writes:** the web UI wraps its handler in Go's `http.CrossOriginProtection`, so a page on another site can't match, remove or sync books from the user's browser. Reads, and non-browser clients that send no Origin or Sec-Fetch-Site, pass.
- **Shared client:** the Hardcover client is safe to share between the scheduled sync and the web UI. The cached user id is guarded, the limiter guards its own state, and CI runs `go test -race`.
- **SQLite:** a busy timeout makes a second writer wait for the lock instead of failing with "database is locked".
- **Remove:** the preview returns its plan: the logged writes with entry and read ids, the Hardcover entry as it stands, and the summary shown. Remove recomputes it under the sync lock, and answers 409 ("open Remove again") if it changed or is missing. A review added, or a write logged, between preview and confirm is never deleted unseen.

## How it works

- **Batched last-listened lookups:** `GET /1.0/annotations/lastpositions?asins=…` returns `last_position_heard.last_updated` for up to 25 books a request. The sync asks only for books whose state changed since the last sync, so a steady library costs one or two requests. An ASIN that the lookup didn't answer is deferred to the next sync with nothing written. An answered book with no record stays undated. Kids-profile books aren't looked up.
- **Evidence columns:** `sync_state` gains `completed_at`, `marked_at`, `reset_seen_at`, `last_listened_at` and `baseline_at`. Only `RecordEvidence` writes them, so skips, review holds, failed writes and restarts don't lose them. The migrations are additive.
- **Held books:** a new `held_activity` table records each held book with its reason, for example "no start from the beginning was seen". It's released when the book syncs.
- **Kids profiles:** the library read asks for Audible's undocumented `profile_sharing` response group. A book is kids-shared when a CHILD profile is listed under `promotable_for`. This was checked on a 236-book library, where 57 books carry it, including every book the account holder named, and they confirmed about 57 are shared. The result is stored as `review_books.kids_shared`, migrated.
- **Policy:** `sync.Policy` (the sync mode plus `AskKids`) is the one definition of waiting. The sync, the review message, the Review list, Matches and the waiting count all use it.
- **go-audible:** `GetRaw` for read-only GETs, `GetLastPositionsRaw`, and decoding of `origin_type` and `profile_sharing`.
- **Benchmark:** a matching benchmark over labelled cases with a fake Hardcover catalog. It reports wrong matches, ambiguous books accepted, wrong editions, misses and lookup failures, with the requests and fields each case spent. The full run is opt-in with `BENCH=1`. A small set of verdicts always runs in CI (`TestMatchingBenchmarkCI`). `Client.WithEndpoint` is the only non-test change.
- **Development tools**, read-only and not in `sync-tool` or the image:
  - `tools/probe-activity` checks the last-positions endpoint against a real library.
  - `tools/probe-sharing` compares books you name with the rest of the library to find sharing fields. It hides titles, links and IDs.
- **README:** the new setting, the tick boxes and the cross-origin note are documented.

## Testing

- `go test -race ./...`, the frontend tests and lint pass. `dist/` is rebuilt and matches a fresh build.
- New scenario tests cover these cases:
  - a late mark that creates no read;
  - a reset that survives a restart;
  - drops that aren't rereads;
  - completion order;
  - a failed date lookup that defers and then recovers;
  - a re-listen finish held out of order;
  - 65% to 66% without a reset held;
  - a start date moved earlier, importing once;
  - kids-profile and shared books waiting or syncing for each tick box.
- Upstream tests that encoded the old rules are updated to the new ones: a newer finish time reopening a book, and closing reads with no start date.
- Dec 31, 2026 on a home server: the last-positions endpoint returned a last-listened time for 38 of 39 in-progress books, in UTC. The activity build then ran on a fresh database with a start date of Oct 1. Its first sync had no errors and wrote nothing unexpected. Four books were already up to date, 137 were recorded as before the start date, and one with no listening date was held. The tick-box build's first sync had no errors, and 18 shared books waited on the Review page.

## Notes for review

- Each change is its own commit, so it can be reviewed in order or split.
- There's no screen listing held books yet. They're in `held_activity` and the log, and a page would be a follow-up.
- Hardcover's `started_at` on reads is what the order check reads.

🤖 Generated with [Claude Code](https://claude.com/claude-code)
