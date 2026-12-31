# 12. Activity-driven sync and multi-source interoperability

Status: investigation, Dec 31 2026. No code in this change. Main design document: "Audible Hardcover Sync: starting over" (Claude Doc).

## Summary

Treat Audible as one source of reading activity, not as the truth about Hardcover. Publish changes that Audible's own state shows happened, and leave Hardcover's state alone otherwise.

Upstream already does most of this. It compares each book with the state it last synced (`sync_state`), skips unchanged books, never lowers progress, never downgrades a status, and never edits an entry it didn't create apart from moving progress forward. So the simplest viable design is snapshot-based change detection (Strategy B), formalised and with three gaps closed:

1. **First run is an implicit historical import.** The first sync writes every started or finished book. It should start from a date you choose (decided Dec 31), with a preview.
2. **An old Audible completion can close a newer read.** A book first seen as finished on Audible, while Hardcover has it Currently Reading (say from Audiobookshelf), is moved to Read with Audible's old finish date. A completion should only close a read known to have started before it; unknown order goes to review.
3. **Rereads rest on weak evidence.** A drop then a small rise can be a seek. Reopening a finished book needs a second finish or a reset that crosses 10% upward; anything weaker goes to review.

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

### Live check (Dec 31, read-only probe from PR #12 on a real library)

236 books: 39 in progress, 104 finished.

- **`last_updated` exists** for 38 of 39 in-progress books; one book at 59% has no record (`status: DoesNotExist`). Undated books need the review fallback in section 6.
- **It is UTC in practice.** The value has no zone, but on books finished recently it falls seconds after `finished_at_timestamp`, which is UTC.
- **The batch endpoint works.** `GET /1.0/annotations/lastpositions?asins=a,b,c` returned `{asin_last_position_heard_annots: [{asin, last_position_heard: {last_updated, position_ms, status}}]}` for 5 books in one request. Dating a library costs a handful of requests, not one per book.
- **`finished_at_timestamp` can be a "mark as finished" time.** One book was last heard months before its finish time, and three books share finish times seconds apart. The owner confirmed the pattern: he listens to about 99% (the credits are left), and marks books finished later, sometimes several at once. So the finish time is when the book was marked, and the last-listened time is when the listening actually ended. Some of these books still report `is_finished: false` at 98-99%.
- **Many "in progress" books carry an older finish time** (finished, then restarted or reopened, with low percent). Re-listen rules must expect this shape; it is common in a family library.
- **Position and percent disagree by up to 70 points.** `percent_complete` is not the current position (likely the furthest point), so progress writes keep using percent, and position is not a substitute.
- With a start date of 2026-10-01, 1 of 38 dated in-progress books would sync.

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

Per book, each sync. `S` is the last synced state (what this app last confirmed Hardcover reflects, or the baseline), `O` the observed Audible state, `H` the Hardcover entry as read in this run.

1. **No `S` (never synced):** date the book against the start date (section 6). Before it: record `O` as the baseline, no write. On or after it: plan the write. Undated: list for review, no write.
2. **`O` equals `S`:** no write. Hardcover may have moved on; never restore our old view.
3. **Progress up (`O.percent > S.percent`):** write `O` to `H`'s open read only if it is above the progress just read from `H` (`H.read.progress`). The guarantee is scoped to that observation; see section 7 for what remains.
4. **Progress down, not finished:** a reset or a seek back; the two can't be told apart (80% → 65% → 66% may be a seek). Record `O` as the new `S`, no write. Later rises write only under rule 3, so nothing on Hardcover goes backwards.
5. **Newly finished** (`O.finished` and not `S.finished`, or `O.finishedAt` newer than `S.finishedAt`). The **finish date** is the last-listened time when that is earlier than `O.finishedAt` and the book was at 95% or more (listened to the end, marked finished later); otherwise `O.finishedAt`. A book at 95% or more with a finish stamp counts as finished even when Audible reports `is_finished: false` (upstream's tail rule, widened from "within 5 minutes of the end"). Close `H`'s open read only when the order is known:
   - the read started before the finish date → close it with that date;
   - the read started after it → leave `H` alone; list "finished on Audible, still reading elsewhere";
   - the read has no start date, or `O.finishedAt` is missing → order unknown → **review**, no write, unless the action log shows this app opened that read (then it is ours to close).
   - no open read and `H` is Want to Read or absent → today's rules (promote or insert with Audible's date).
6. **Hardcover Read or DNF** is reopened (a new read) only on strong evidence of a re-listen:
   - `O.finishedAt` is newer than `H`'s last finish date (a second finish on Audible), or
   - the book was finished in `S`, is now unfinished, and its percent **crossed** 10% upward between two observations (seen below 10%, then at or above it). Being above 10% after a drop is not enough.
   - Anything weaker (a drop, a partial rise, no finish date on either side) goes to **review** with the evidence, never a write.
7. **Edition:** never changed by progress or completion writes (an edition move is its own planned operation, design doc recommendation 7).

### What each outcome does to `S`

| Outcome | Hardcover | `S` |
| --- | --- | --- |
| Baseline (before start date) | No write | Set to `O`, `baseline_at` = now |
| Intentional skip (rule 2, 4, `H` already ahead, edition mismatch) | No write | Set to `O`: the change is consumed on purpose, with the reason logged |
| Sent to review (rules 1, 5, 6) | No write | **Unchanged**: re-evaluated next run until someone decides |
| Write confirmed | Written | Set to `O` |
| Write failed, timed out or quota hit | Unknown | **Unchanged**: the change stays pending |

Example: a book baselined at 20% (`S` = 20). Audible shows 25%, `H` shows 20%: plan "progress 25%". The write times out, so `S` stays 20. Next run, Audible still 25%: re-read `H`. If `H` shows 25%, the write landed: set `S` = 25, no write. If `H` shows 20%, write again. If Audible has moved to 30% meanwhile, write 30%. The failed attempt never consumes the change.

## 6. First run, start date and historical import

Decided Dec 31: the first sync starts from a **start date** you choose. Activity before it is recorded as a baseline and not written; activity on or after it is written under the usual never-overwrite rules. The default is the day of install (start fresh). A date far in the past imports everything, which is today's behavior.

How each book is dated against the start date:

- **Finished:** `listening_status.finished_at_timestamp`, already in the library call.
- **In progress:** the book's last-listened time, `last_position_heard.last_updated`, read on the first run only through the batch endpoint `GET /1.0/annotations/lastpositions?asins=…` (a few requests for a whole library), falling back to the per-book content metadata call. Checked live on Dec 31 (section 2).
- **Not started:** nothing to write.
- **No date available** (the call fails, the field is missing, or the value can't be parsed): the book is listed for review on the preview with its percent and the reason, and is not written until you include it. The run never guesses.

The first run is always a preview first: `sync-tool sync --since 2026-06-01 --dry-run` or the first-run page lists what will be written, what falls before the date and what couldn't be dated. You can run it again later with an earlier date to import more; books already synced are skipped.

Existing installs keep today's behavior: their `sync_state` is already the baseline.

Still unchecked: whether `last_updated` moves on a scrub without listening. A manual "mark as finished" sets `finished_at_timestamp` without new listening (section 2), so a finish time alone doesn't date listening.

## 7. Multi-writer policy

No direct communication, shared database, lock or coordinator. What each writer can guarantee on its own:

- Never write a progress value at or below the one it just read from Hardcover; never downgrade status; never reopen Read or DNF without strong re-listen evidence (rule 6); never change an edition or dates it didn't write.
- Write only on new evidence from its own source; never re-publish an unchanged snapshot.
- Finish only reads whose order against the finish is known (rule 5).

What remains, and is documented as a limitation:

- **Read-then-write race.** Both writers read 30%; ABS writes 80%, then this app writes 50%. Each write was above what its writer saw, but the final value regresses to 50%. A conditional update (`where progress_seconds < X`) would close this, but Hardcover's mutations take an id and an object, and a conditional form is unverified. Until it is, the guarantee is only "never below the value this run observed", and the window is the time between the read and the write (milliseconds, once per book per sync). The next run of either tool restores the higher value only if its own source has it.
- A finish from Audible and a re-listen started in ABS within the same sync window can still race.
- With ABS in active-progress-only mode, ABS never writes completions, so completions for books heard in ABS reach Hardcover only from Audible (if the book is in both) or by hand.

## 8. Persistence

No new tables. On `sync_state`: `baseline_at` (set when a book is recorded without a write, so rule 1 can tell baseline books from synced ones) and `finished_at` (the Audible finish time last synced, for rules 5 and 6). Review items reuse `review_books` with a reason. The start date is a setting. Optional for C: `review_books.last_listened_at`. Upstream's `sync_state` and `review_books` already separate synced from observed.

## 9. Configuration

Keep it to one choice until the signals are verified:

```yaml
sync:
  progress_policy: standard   # standard (today) | changes_only (rules above) | off (library only)
  start_date: install         # first sync writes activity on or after this date (install day by default)
```

No activity window: Audible has no sessions to window. Existing installs stay on `standard`.

## 10. Failure and retry

- `S` changes only as the table in section 5 says: a failed, timed-out or quota-stopped write leaves it unchanged, so the change stays pending.
- Mutations are never retried at the transport level (today). Before writing a book whose last attempt failed or timed out, the next run re-reads `H` and treats a value that already matches `O` as a confirmed write.
- Quota exhaustion stops the run (today) and leaves the rest pending the same way.

## 11. Request cost

B adds no Audible or Hardcover requests during normal syncs; it removes writes, since baseline books are never written. The first run adds a few Audible requests, once, to date in-progress books through the batch endpoint. C, if ever built, adds one Audible request per changed book per sync. An import from an earlier date costs what today's first sync costs, once, on request.

## 12. Tests

Plan-level tests (design doc recommendation 4), with user-book state in the benchmark's fake Hardcover:

- unchanged progress;
- first discovery: before the start date, after it, undated;
- Audible 20% vs Hardcover 60% (skip), Audible 80% vs Hardcover 60% (write);
- baselined at 20%, Audible 25%, write times out; next run with `H` at 25% (record, no write), at 20% (write again), and Audible at 30% (write 30%);
- an intentional skip consumes the change; a review item doesn't;
- old completion vs newer open read; newly observed completion;
- completion with no start date on the open read; completion with no Audible finish time; both missing; the read opened by this app (closes);
- listened to 99% in May, marked finished Dec 1: finish date is May (the last-listened time), and the read is ordered against May; several books marked finished seconds apart each keep their own listening date; a book marked finished at 40% keeps the mark date;
- drop 80% → 65% → 66% (no write); finished book reset to 5% then 12% (reopen); finished book at 65% (review, no reopen);
- second finish on Audible newer than Hardcover's last finish (reopen and finish);
- manual edition kept; another app advanced progress;
- the read-then-write race, as a documented failing scenario.

## 13. Known limitations

- No listening timestamps without an extra call, so ordering against other writers is approximate.
- A reset and a long seek backwards can't be told apart; both just become the new baseline.
- The read-then-write race in section 7: a lower value can land after a higher one.
- Books whose completion order is unknown wait for a person.

## 14. Recommended approach and upstream fit

1. Fix rule 5 (old completion closing a newer read; unknown order to review) as a small upstream bug fix: clear standalone value.
2. Add the first-run start date, with its preview and per-book dating, as one upstream PR after the plan/dry-run refactor (design doc roadmap step 11), once the live check in section 6 confirms `last_updated`.
3. Add the re-listen rules (rule 6) with tests.
4. Revisit the hybrid only with benchmark or live evidence.

Each is small and testable, and none needs new infrastructure.
