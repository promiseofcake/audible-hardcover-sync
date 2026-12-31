# 12. Activity-driven sync and multi-source interoperability

Status: investigation, Dec 31 2026. No code in this change. Main design document: "Audible Hardcover Sync: starting over" (Claude Doc).

## Summary

Treat Audible as one source of reading activity, not as the truth about Hardcover. Publish changes that Audible's own state shows happened, and leave Hardcover's state alone otherwise.

Upstream already does most of this. It compares each book with the state it last synced (`sync_state`), skips unchanged books, never lowers progress, never downgrades a status, and never edits an entry it didn't create apart from moving progress forward. So the simplest viable design is snapshot-based change detection (Strategy B), formalised and with three gaps closed:

1. **First run is an implicit historical import.** The first sync writes every started or finished book. It should start from a date you choose (decided Dec 31), with a preview.
2. **An old Audible completion can close a newer read.** A book first seen as finished on Audible, while Hardcover has it Currently Reading (say from Audiobookshelf), is moved to Read with Audible's old finish date. A completion should only close a read when Audible's `finished_at_timestamp` is after that read started.
3. **A reset without finishing goes unseen.** Progress that drops (a restart from the beginning) is ignored until it passes the last synced percent.

Audible exposes one reliable activity timestamp in today's library call, `finished_at_timestamp`. It has a per-book last-listened timestamp (`last_position_heard.last_updated`) only through a separate per-book content call. That makes a cheap hybrid possible later: the snapshot finds the few books that changed, and only those cost an extra call to date the activity. I don't recommend building the hybrid until the benchmark and live checks show the snapshot is not enough.

## 1. Audiobookshelf Hardcover Sync v5.0.0 (verified against source)

Source: `drallgood/audiobookshelf-hardcover-sync` tag `v5.0.0` (commit `24b8dda`, Dec 19 2026). Files: `internal/sync/sync_book.go`, `internal/sync/service.go`, `internal/sync/state/state.go`, `internal/api/audiobookshelf/client.go`, `internal/api/hardcover/asin_lookup.go`.

### What `sync.active_progress_only` does

- **Evidence is listening sessions, not library progress.** `freshPlaybackEvidence` takes the newest ABS listening session for the item and user with `timeListening > 0`, `currentTime > 0` and `updatedAt` inside the window. Imported `/api/me` progress never authorises a write.
- **Window:** the longer of 24 hours and the sync interval (`activeProgressWindow`).
- **Finished items are ownership-only.** `decideActiveProgress` returns no write for `IsFinished` or a 100% status. With this setting on, ABS does not mark books Read on Hardcover. Only a pending finished-date restoration from an earlier run can still replay.
- **Unread items** create no read; only the existing Want to Read status path may run.
- **New user book** only with fresh positive playback, and never from a session already applied (`WasSessionStarted` replay guard, persisted per item as `StartedSessionIDs`).
- **Existing open read** advances only `progress_seconds`, only when the session position beats the read's progress by at least max(60 s, 1% of the runtime), and never past the edition runtime.
- **Finished or DNF entries are never reopened.** A finished history gets a new read only with fresh playback (a re-listen).
- **Edition is never changed.** A user book or read on another edition is "needs review"; progress is not continued.
- **Unknown Hardcover state means no write** (status unavailable, reads unreadable, runtime unknown).

### Listening sessions

`GetListeningSessions` pages `/me/listening-sessions` newest first, filters `since` client-side because the server ignores it, tolerates one minute of client clock skew, and stops once a page is wholly older than the cutoff. Sessions are fetched once per run and cached.

### Faster identifier resolution

v5 roots ASIN queries at the tables themselves instead of filtering `books` through nested relationships:

- Audiobooks match **only through Audible mappings**: `book_mappings(where: {external_id: {_in: ["ASIN:us", "ASIN:uk", ...]}, edition: {reading_format_id: {_eq: 2}}})`, one entry per Audible region.
- `editions.asin` is matched **for ebooks only**; ABS treats it as the Kindle ASIN.
- More than one distinct book/edition for one ASIN returns `ErrASINLookupConflict`: an explicit ambiguity.

Comparison:

| | Upstream | Our fork | ABS v5 |
| --- | --- | --- | --- |
| Audible mappings | Not checked | `external_id IN ("ASIN:us", "ASIN")`, platform 32 | `external_id IN` every region, audio editions only |
| `editions.asin` for an audiobook | Yes, with ISBN, `limit: 1` | Yes, ranked below the mapping | No (ebooks only) |
| Conflicting identities | First row wins | Ranked; equal-strength conflicts are no match | Explicit conflict error |
| Requests | 1 | 1 (3 top-level fields) | 1 per lookup kind |

Our benchmark (PR #10) shows the fork still accepts a conflict when the mapping and the edition ASIN point at different books, because the mapping outranks it. ABS's rule (any two identities is a conflict) is the one to adopt.

### Collection mirroring and operations

v5 mirrors Hardcover Want to Read and lists into ABS (one direction), and dropped headless single-user mode for an always-running web app. For us: directional authority per responsibility is a good pattern; mirroring is out of scope; and the CLI, `sync-tool sync` and headless runs stay. Core sync logic keeps no web-server dependency (it has none today).

## 2. Audible activity signals

Sources: the vendored `go-audible` client (`third_party/go-audible/library.go`), our `internal/audible/client.go`, and the community documentation of Audible's API (audible.readthedocs.io, "External Audible API"). Nothing was called live.

| Signal | Endpoint and field | Meaning | Precision and zone | Extra cost | Status |
| --- | --- | --- | --- | --- | --- |
| Percent complete | `GET /1.0/library`, `listening_status.percent_complete` (also top-level `percent_complete`) | Furthest or current position as a percent | Float | None, already fetched | In use |
| Finished flag | `is_finished`, `listening_status.is_finished` | Marked or played to the end | Bool | None | In use |
| Finish time | `listening_status.finished_at_timestamp` | When the book was last finished; restamped on a restart after finishing (upstream relies on this) | Timestamp string, zone to confirm | None | In use |
| Time remaining | `listening_status.time_remaining_seconds` | Seconds left | Seconds | None | Fetched, unused |
| Purchase date | `purchase_date` | When bought | Date-time | None | Fetched, unused |
| Date added | `library_status.date_added` | When added to the library | Date-time | None | Fetched, unused |
| Rating | `provided_review.ratings` | User's Audible stars | 1-5 | None | In use |
| Last listened | `last_position_heard.last_updated`, `.position_ms`, `.status` (content metadata response group, also `GET /1.0/annotations/lastpositions?asins=`) | When the position last changed, and where | ms position; timestamp like `2023-09-09 09:08:35.881`, no zone given | 1 request per book (the batch endpoint's response is undocumented) | Not used |
| Finished events | `GET /1.0/stats/status/finished?asin&start_date` | Finished-status history | Undocumented | 1 per book or query | Not used |
| Listening totals | `GET /1.0/stats/aggregates` | Daily or monthly totals, not per book | Day/month | 1 | Not useful per book |
| Incremental library | `purchased_after`, undocumented `state_token` | New purchases, not listening changes | | | Not useful for activity |

Not available: listening sessions, per-device sync times, explicit reset events. There is no "since" parameter for listening data.

To verify live, read-only, before relying on any of it: the zone of `finished_at_timestamp` and `last_updated`; whether `last_updated` moves on a manual "mark as finished" or "mark as unfinished", or on a scrub without playback; whether progress from another device appears in the library call without opening the app; whether the batch `lastpositions` endpoint returns `last_updated` for many ASINs at once. Never treat an API timestamp as proof of listening.

## 3. Existing upstream change detection

- `desiredStatus`: finished (or a tail replay within 5 minutes of the end with a finish stamp) → Read; percent > 0 → Currently Reading; else not started (skipped).
- `sync_state` holds the **last synchronised** state: status, percent, book id, re-listen read id. It is written after a successful write. On a progress-write failure it records 0% so the next sync retries.
- `review_books` holds the **last observed** state (status, percent, first seen), written on every sync before any decision.
- A book is **unchanged**, with no Hardcover work, when its synced status equals the observed status and percent did not go up (`progressedSince`).
- For entries already on Hardcover: never downgrade, never change rating, dates or edition; only raise progress on an open read (`pushExistingProgress` compares percents, never lowers); Want to Read is promoted; Currently Reading is finished when Audible finishes (`finishCurrentlyReading`, with Audible's finish date); a re-listen opens a new read when Audible's finish stamp is newer than Hardcover's last finish and the book is back under 10%, or when Audible progress rises on a book Hardcover has Read but Audible never finished.

## 4. Strategies

| | A. Timestamps | B. Snapshot | C. Hybrid |
| --- | --- | --- | --- |
| Signal | `last_updated` per book | Compare with last synced state | B to find changes, A to date them |
| Extra requests | 1 per book per sync | None | 1 per changed book |
| Orders events against Hardcover | Yes, roughly | No | Yes, for changed books |
| First run | Window can skip stale books | Needs a baseline | Baseline, then dated changes |
| Reset and re-listen | Visible via position + time | Percent drop is visible, reason isn't | Better |
| State | None new | Existing tables | One timestamp per book |
| Depends on unverified API | Yes | No | Partly |

Recommendation: **B now, C later only if needed.** B needs no new API and little new state, matches upstream's model, and its known blind spots (ordering against other writers, resets) are narrow once the rules below are in place. C's extra cost scales with changes, not library size, so it stays affordable if the benchmark shows B misses real cases.

## 5. Proposed activity detection (Strategy B)

Per book, each sync, with `S` = last synced state, `O` = observed Audible state, `H` = Hardcover entry:

1. **No `S` (never synced):** date the book against the start date (section 6). Before it: record `O` as the baseline without writing. On or after it: plan the write. Undated: list for review.
2. **`O` equals `S`:** no write (today's rule). Hardcover may have moved on; never restore our old view.
3. **Progress up (`O.percent > S.percent`):** raise progress on `H`'s open read only, never past `H`'s own progress backwards (today's rule).
4. **Newly finished (`O.finished` and not `S.finished`, or a newer finish stamp):** close the open read only if it started before `O.finishedAt` (or has no start). If `H` has a read started after it, leave `H` alone and list the book as "finished on Audible, still reading elsewhere".
5. **Progress down by more than 10 points, not finished:** a reset or a seek back. Record it as the new baseline without writing; if it later rises past 10% with no Hardcover read open, treat it as a re-listen (today's re-listen rules).
6. **Hardcover Read or DNF:** never reopened without a re-listen signal (today's rule).
7. **Edition:** never changed by progress or completion writes (an edition move is its own planned operation, design doc recommendation 7).

`S` advances only after the write it implies succeeds, so a failed write is retried and never silently lost. Observation (`review_books`) and sync (`sync_state`) stay separate, as they are today.

## 6. First run, start date and historical import

Decided Dec 31: the first sync starts from a **start date** you choose. Activity before it is recorded as a baseline and not written; activity on or after it is written under the usual never-overwrite rules. The default is the day of install (start fresh). A date far in the past imports everything, which is today's behavior.

How each book is dated against the start date:

- **Finished:** `listening_status.finished_at_timestamp`, already in the library call.
- **In progress:** the book's last-listened time, `last_position_heard.last_updated`, read once per in-progress book on the first run only. The vendored client already calls `GET /1.0/content/{asin}/metadata` for chapters; the same call with the `last_position_heard` response group should return it (seen in a captured response, not yet checked live).
- **Not started:** nothing to write.
- **No date available** (the call fails, the field is missing, or the value can't be parsed): the book is listed for review on the preview with its percent and the reason, and is not written until you include it. The run never guesses.

The first run is always a preview first: `sync-tool sync --since 2026-06-01 --dry-run` or the first-run page lists what will be written, what falls before the date and what couldn't be dated. You can run it again later with an earlier date to import more; books already synced are skipped.

Existing installs keep today's behavior: their `sync_state` is already the baseline.

Before building this, one read-only live check on your library: does `last_updated` exist for in-progress books, what time zone is it in, and does it move on a manual "mark as finished" or a scrub without listening?

## 7. Multi-writer policy

No direct communication, shared database, lock or coordinator. What each writer can guarantee on its own:

- Never lower progress, never downgrade status, never reopen Read or DNF without a re-listen, never change an edition or dates it didn't write.
- Write only on new evidence from its own source; never re-publish an unchanged snapshot.
- Finish only reads that started before the finish.

What remains impossible without coordination, and is documented as a limitation: two tools advancing the same open read can't be told apart from one tool; the later write wins, but neither lowers progress. A finish from Audible and a re-listen started in ABS within the same sync window can still race. With ABS in active-progress-only mode, ABS never writes completions, so completions for books heard in ABS reach Hardcover only from Audible (if the book is in both) or by hand.

## 8. Persistence

No new tables. One column: `sync_state.baseline_at` (when the book was first recorded without writing), so rule 1 can tell baseline books from synced ones. Optional for C: `review_books.last_listened_at`. Upstream's `sync_state` and `review_books` already separate synced from observed.

## 9. Configuration

Keep it to one choice until the signals are verified:

```yaml
sync:
  progress_policy: standard   # standard (today) | changes_only (rules above) | off (library only)
  start_date: install         # first sync writes activity on or after this date (install day by default)
```

No activity window: Audible has no sessions to window. Existing installs stay on `standard`.

## 10. Failure and retry

- Mutations are never retried at the transport level (today). A timed-out write is checked against Hardcover on the next sync before anything else is written for that book.
- `sync_state` advances only on success, so an outage keeps the change pending; the next sync sees `O` differ from `S` and tries again.
- Quota exhaustion stops the run (today) and leaves the rest pending the same way.

## 11. Request cost

B adds no Audible or Hardcover requests during normal syncs; it removes writes, since baseline books are never written. The first run adds one Audible request per in-progress book, once, to date it against the start date (for most libraries a few dozen). C, if ever built, adds one Audible request per changed book per sync. An import from an earlier date costs what today's first sync costs, once, on request.

## 12. Tests

Plan-level tests (design doc recommendation 4) for each row of the scenario table: unchanged progress; first discovery with history (before the start date, after it, undated); Audible 20% and Hardcover 60%; Audible 80% and Hardcover 60%; old completion vs newer open read; newly observed completion; manual edition kept; another app advanced progress; progress drop then rise; a failed write then retry; a timed-out write; no timestamps. The benchmark's fake Hardcover gains user-book state for these.

## 13. Known limitations

- No listening timestamps without an extra call, so ordering against other writers is approximate.
- A reset is indistinguishable from a long seek backwards until progress rises again.
- Concurrent writers on the same read can't be detected, only kept from going backwards.

## 14. Recommended approach and upstream fit

1. Fix rule 4 (old completion closing a newer read) as a small upstream bug fix: clear standalone value.
2. Add the first-run start date, with its preview and per-book dating, as one upstream PR after the plan/dry-run refactor (design doc roadmap step 11), once the live check in section 6 confirms `last_updated`.
3. Add the reset rule with tests.
4. Revisit the hybrid only with benchmark or live evidence.

Each is small and testable, and none needs new infrastructure.
