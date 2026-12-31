<h1 align="center">
  <img src="internal/webui/frontend/public/favicon.svg" width="56" alt=""><br>
  audible-hardcover-sync
</h1>

<p align="center">
  Keep your <a href="https://hardcover.app">Hardcover</a> shelves in step with what you listen to on Audible.
</p>

<p align="center">
  <a href="https://github.com/kbuechl/audible-hardcover-sync/actions/workflows/docker.yml"><img src="https://github.com/kbuechl/audible-hardcover-sync/actions/workflows/docker.yml/badge.svg" alt="Build"></a>
  <a href="https://github.com/kbuechl/audible-hardcover-sync/pkgs/container/audible-hardcover-sync"><img src="https://img.shields.io/badge/ghcr.io-image-2f5d50?logo=docker&logoColor=white" alt="Container image"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/kbuechl/audible-hardcover-sync" alt="Go version">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-b08d3e" alt="MIT license"></a>
</p>

<p align="center">
  <img src="assets/screenshots/matches.png" alt="The Needs you page: unmatched audiobooks on the left, Hardcover search results with a highlighted best match on the right" width="860">
</p>

## Features

- **Finished books become Read, in-progress books Currently Reading**, with
  the audiobook edition, finish date, your Audible star rating and
  listening progress.
- **Re-listens count.** Starting a Read book again on Audible adds a new
  read on Hardcover instead of overwriting the old one.
- **Never undoes your edits.** Books already on your Hardcover shelves keep
  their status, rating and dates; only listening progress moves forward.
  Want to Read is the exception: start the audiobook and it moves to
  Currently Reading.
- **Clean matches sync on their own; the rest wait for you.** Each sync
  updates books that match cleanly without asking. Anything it can't
  settle goes to **Needs you**, where the web UI suggests the likeliest
  Hardcover book; confirm it in one tap, on desktop or phone.
- **Missing audiobooks can be added from Audible.** When Hardcover has no
  audiobook edition for a book, or hasn't linked it to your Audible copy,
  one tap has Hardcover import it from Audible as an edition of that book.
  A book that isn't on Hardcover at all can be added from Needs you. See
  [Adding from Audible](#adding-from-audible).
- **Choose which books sync.** On a shared Audible account, other
  people's books don't have to land on your shelves. Sync everything, skip
  shared books, or review them first on the Review page.
- **Undo a sync.** Remove from Hardcover deletes what the sync added for a
  book, and marks the book Not wanted so it stays gone.
- **Notifications** to Discord, Slack, ntfy, Telegram, email and
  [more](https://containrrr.dev/shoutrrr/) when books need you, including
  books waiting for your review, and when you finish one, with a link to
  rate it.
- **Set up entirely in the browser.** Connect Audible and Hardcover,
  pick a schedule and add notifications without touching a config file.

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/how-it-works-dark.svg">
  <img src="assets/how-it-works-light.svg" alt="Audible feeds audible-hardcover-sync, which writes to Hardcover after an ISBN/ASIN or fuzzy title and author match; books without a confident match go to the Needs you page for you to confirm, with optional notifications">
</picture>

Audible has no public API, so this uses a vendored, extended fork of the
reverse-engineered [`go-audible`](https://github.com/mstrhakr/go-audible)
client. Each sync reads your library and listening progress, matches
every book to Hardcover by ISBN or ASIN first and then by a scored
title-and-author search, and writes the result. See
[Sync behavior](#sync-behavior) for the details.

> [!WARNING]
> **The web UI has no login.** Anyone who can reach it can see your
> library and change matches that are written to your Hardcover account.
> Run it on your home network or behind a VPN only. Don't port-forward it,
> and don't put it behind a public reverse proxy without adding
> authentication in front of it.

## Requirements

- Docker with the Compose plugin (amd64 or arm64).
- An Audible account on the **US** marketplace (audible.com). Other
  marketplaces aren't supported yet.
- A Hardcover account and API token: hardcover.app → Settings → API.
  Pick the **E-reader / sync client** preset when creating the token. It
  covers everything the app needs; avoid `all`. If you'd rather choose
  scopes yourself, these are the minimum:

  | Scope | Used for |
  |---|---|
  | `read:catalog` | Finding your Audible books on Hardcover |
  | `read:library` | Checking what's already on your shelf, including private entries |
  | `read:me:content` | Showing your username on the Setup page |
  | `write:library` | Adding books and updating status and reading progress |
  | `write:catalog:append` | Optional: [adding audiobooks from Audible](#adding-from-audible) to Hardcover's catalog |

## Quick start

1. Get the compose file and start it:
   ```bash
   mkdir audible-hardcover-sync && cd audible-hardcover-sync
   curl -fsSLO https://raw.githubusercontent.com/kbuechl/audible-hardcover-sync/main/docker-compose.yml
   docker compose up -d
   ```
2. Open `http://localhost:8080` and finish the first-time setup below.

The compose file only listens on the machine itself. To open the UI from
another device on your network, change `127.0.0.1:8080:8080` in
`docker-compose.yml` to `<your LAN IP>:8080:8080`.

> [!IMPORTANT]
> ### First-time setup
>
> The UI opens on **Setup** until both accounts are connected.
>
> 1. **Connect Audible.** Sign in on the Amazon page that opens. You'll
>    land on a page that may look like an error: copy its full address
>    and paste it back into the UI.
> 2. **Add your Hardcover token** from hardcover.app → Settings → API. It's
>    checked, saved on the server and never shown again.
> 3. **Pick a schedule** under Preferences (default every 6 hours) and
>    press **Sync now**.
>
> The first sync of a large library takes a while: Hardcover's free API
> allows about 60 requests a minute, and the tool paces itself to that.
> Afterwards, check **Needs you** for books it couldn't place, and add a
> **Notifications** service to hear about new ones. Sharing an Audible
> account? Pick **Which books to sync** under Preferences before the first
> sync (see [Review](#review)).

<p align="center">
  <img src="assets/screenshots/review.png" alt="The Review page: four shared audiobooks waiting, each with Sync and Not wanted buttons" width="860">
</p>

<table>
  <tr>
    <td width="62%"><img src="assets/screenshots/setup.png" alt="Setup page: Audible and Hardcover connected, last sync results and preferences"></td>
    <td width="38%"><img src="assets/screenshots/phone-matches.png" alt="Needs you page on a phone"></td>
  </tr>
  <tr>
    <td><img src="assets/screenshots/notifications.png" alt="Notifications page with two services and a form to add another"></td>
    <td><img src="assets/screenshots/phone-setup.png" alt="Setup page on a phone"></td>
  </tr>
</table>

Prefer the terminal? `docker compose run --rm sync-tool auth` connects
Audible from there instead, and `HARDCOVER_API_TOKEN` can supply the
token (see [Configuration](#configuration)).

### Already running Compose stacks?

Add the service to an existing compose file instead:

```yaml
  audible-hardcover-sync:
    image: ghcr.io/kbuechl/audible-hardcover-sync:latest
    restart: unless-stopped
    volumes:
      - ./audible-hardcover-sync:/data
    ports:
      # No login on the web UI: LAN only, never exposed to the internet.
      - 8080:8080
```

Then `docker compose up -d audible-hardcover-sync` and finish setup in
the web UI.

## Configuration

Sync schedule, match strictness, which books sync and the address used in
notification links are set in the web UI under **Setup → Preferences**. The rest is
optional environment variables, set in `.env` or the service's
`environment`.

| Variable | Default | What it does |
|---|---|---|
| `HARDCOVER_API_TOKEN` | | Your Hardcover API token, instead of setting it in the UI. When set, the UI can't change it. |
| `CREDENTIALS_KEY` | | Opt-in: a passphrase that encrypts the saved Audible login and Hardcover token (AES-256-GCM). See [Credentials](#credentials). |
| `LOG_LEVEL` | | Set to `debug` to log every Hardcover request and retry. |

Everything the tool saves (`state.db`, `credentials.json` and
`hardcover-token`) goes in the `/data` volume. To change the web UI's port, change the host side of the
port mapping (e.g. `9000:8080`).

Running the binary outside Docker? `DATA_DIR` (default `/data`) and
`WEB_UI_PORT` (default `8080`) set the data folder and listen port.

## Credentials

Connecting Audible registers this tool as an Audible device and saves
that device's tokens to `/data/credentials.json`. A Hardcover token
entered in the UI is saved to `/data/hardcover-token`. Both files have
owner-only permissions. Your Amazon password is never stored.

The web UI never shows either one again: it only shows whether each is
connected and your Hardcover username. Anyone with the files themselves
can use your accounts, though.

- **Plain by default.** Without `CREDENTIALS_KEY` the files are stored
  as-is.
- **Opt-in encryption.** Set `CREDENTIALS_KEY` to any long passphrase
  (e.g. `openssl rand -base64 32`). Existing files are encrypted on the
  next start or sync, with no new login needed. This mostly protects
  copies of the data folder, like backups, so keep the key somewhere
  other than that folder.
- **Lost the key?** Delete both files and connect again in the UI.
- **Log out.** Setup → Audible → **Log out** removes the device from your
  Amazon account and deletes the saved login. If the file ever leaks,
  you can also remove the device on Amazon (Manage Your Content and
  Devices → Devices).

## Commands

The image's entrypoint is `sync-tool`; the default command is `serve`.

| Command | What it does |
|---|---|
| `docker compose run --rm sync-tool auth` | Log in to Audible from the terminal instead of the UI. |
| `docker compose run --rm sync-tool sync` | Run one sync now and exit. |
| `docker compose up -d` | Run the web UI, sync at start and then on the schedule set in the UI. |

## Updating

```bash
docker compose pull && docker compose up -d
```

Images are tagged `latest` (the `main` branch), `sha-<commit>`, and a
version (`1.2.3`, `1.2`) for each release. Pin a version tag for
predictable updates.

Not using Docker? Each [release](https://github.com/kbuechl/audible-hardcover-sync/releases)
also has `sync-tool` binaries for Linux, macOS and Windows (amd64 and
arm64). Run `sync-tool serve`, with `DATA_DIR` pointing at a writable
folder.

## Troubleshooting

- **`skipping sync until setup is finished`** in the logs: Audible or
  Hardcover isn't connected yet. Open the web UI's Setup page.
- **Audible errors after it worked before**: the saved login expired.
  Setup → Audible → **Reconnect**.
- **`file is encrypted; set CREDENTIALS_KEY`**: the key was removed or
  changed. Put it back, or delete the saved files and connect again.
- **Lots of `unmatched`**: Hardcover search was down or the books aren't in
  its catalog. Unmatched books are retried every sync; match the rest by
  hand in the web UI.
- **`status 429` / `408` in the logs**: Hardcover rate limits or timeouts.
  Lookups are retried; failed writes are picked up on the next sync.
- **Start over**: Setup → Sync → **Reset sync history**. Your Hardcover
  library, logins and notification settings are kept; the next sync
  re-checks every book.

## Review

Your own books sync automatically, but books shared into your Audible
account (which may have been listened to by someone else in the household)
wait for your review out of the box. Choose what happens under **Setup →
Preferences → Which books to sync**:

| Mode | Your own books | Shared books |
|---|---|---|
| Sync everything | sync | sync |
| Skip shared books | sync | left out, no messages |
| Confirm shared books (default) | sync | wait on the Review page |
| Confirm unsure books | sync when the match is clean, otherwise wait on the Review page | wait on the Review page |
| Confirm every book | wait on the Review page | wait on the Review page |

Under **Confirm unsure books**, your own book doesn't wait when its match
is clean: it syncs like any other. **Confirm every book** holds every book,
clean or not. Clean means Hardcover has an audiobook edition of it
found by its ASIN, its Audible link or its ISBN, or by a Strict title and
author match (0.95). Up to 25
waiting books are looked up per sync, the ones looked at longest ago first,
so every book gets its turn. Shared books always wait under the
Confirm modes.

Audible marks books shared from another account, but not whose they are,
so "shared" means any book shared into yours. Upgrading switches to
**Confirm shared books**: only new shared books wait. Changing the mode
only affects books you haven't decided on: books already synced keep
syncing and nothing is removed from Hardcover.

The **Review** page has three lists: **Waiting**, **Synced** and **Not
wanted**, with title search and select-all for bulk choices.

- **Sync** sends the book through the normal sync on the next run. If it
  can't be matched, it goes to Needs you as usual.
- **Not wanted** keeps a book out of Hardcover for good. It's hidden from
  Waiting and from every message, and you can change it back from the Not
  wanted list.
- **Remove from Hardcover** undoes what the sync did for a book, for
  books synced from this version on. A book the sync added is deleted from
  Hardcover, along with its reads. A book the sync moved up from Want to
  Read goes back to Want to Read and the edition it had, and only the reads
  the sync added are deleted; the rating the sync set stays. A re-listen read the sync
  started is deleted too. Afterwards the book is Not wanted, so the next
  sync doesn't add it again; set it back to Sync to re-add it. If your own rating, review, notes or reads would go too, the
  confirmation says so before anything is deleted. Anything you added on
  Hardcover yourself is otherwise left alone.
  Remove only undoes writes the sync logged: a book that was already on
  your Hardcover shelf, or synced before the log existed, has no Remove.
  It does exactly what the confirmation showed; if the book's log changed
  in between, nothing is deleted and you're asked to open Remove again.

Your decisions survive **Reset sync history**.

Under **Notifications → Books waiting for review**, pick how often to hear
about waiting books: after each sync (default), once a day, once a week or
Off. Each book is mentioned once, and a message always covers all new
waiting books at once.

## Adding from Audible

Hardcover's catalog is edited by its users, and many audiobooks are
missing, or are there without the Audible ASIN that would let the sync
match them exactly. Hardcover can import an audiobook from Audible
itself, with its title, narrators, length and cover, and the web UI
offers that import on the **Needs you** page. Nothing is added unless you
press a button: the import changes Hardcover's shared catalog, not just
your library.

- **Audiobook editions to add** lists synced books whose audiobook edition is missing on
  Hardcover, or isn't linked to your Audible copy. Books synced before this
  version are checked a few at a time, 10 per sync, and books still
  missing one are checked again weekly, since anyone can add it. **Add from Audible**
  imports the audiobook as an edition of the book it's matched to, next to
  its ebook and print editions. **View on Hardcover** opens the book, where
  you can report anything else that's wrong (authors, duplicates) for a
  librarian to fix. **Dismiss** hides a book from the list. **Add all
  missing** first shows what it would queue (how many books have no
  audiobook, how many have one that isn't linked, and what it leaves out:
  Not wanted books, and imports that are waiting, still being checked or
  landed elsewhere), then queues exactly those books once you confirm.
- **Not matched yet** offers **Add to Hardcover from Audible** under the search
  results for a book that isn't on Hardcover. If Hardcover has exactly one
  book with the same title and author, the audiobook is added to that book
  instead of as a new one. A subtitle like "A Novel" doesn't count as a
  difference, but "The Graphic Novel" does, and a book Audible lists no
  author for is never attached automatically. The book is matched to the
  result and syncs on the next run.

Every Add goes into an import queue saved on the server, and one import
runs at a time, in order. The page shows how far the queue has got, which
book is being added, how many were added, failed or need a look, with
**Try again** and **Remove from list** on each problem, **Stop waiting
imports** and **Clear added**. Stopping only drops imports that haven't
been sent to Hardcover; one that was sent is checked until it finishes. A sync only delays the queue;
no sync runs during an import, and an import never gives up waiting for
one. The queue carries on after a restart: an import that was running is
only checked, never sent twice. An import Hardcover is still fetching is
checked again every 30 seconds, and one that couldn't reach Hardcover is
tried up to 5 times in a row. The server always chooses which Hardcover book the
audiobook is added to, and an import is skipped if the book's match
changed after it was queued. Marking a book Not wanted, or dismissing it,
drops its waiting import.
Each book is imported once and then leaves the list, even if Hardcover reuses an existing edition without linking it
to the ASIN; the match is still saved, and **View on Hardcover** is where
to report the missing link. Your Hardcover entry for a book keeps its
current edition, except a Want to Read entry, which moves to the linked
audiobook edition when you start listening.

### Fix editions

Books synced before the app could tell which edition carries your Audible
ASIN may sit on a print or ebook edition on your Hardcover shelf, so their
length and progress come from the wrong edition. **Fix editions** on the
**Needs you** page finds them: **Find books to fix** reads your Hardcover
library once and lists every book whose entry isn't on the audiobook
edition linked to your Audible copy. Nothing changes until you press
**Move**.

- By default only entries the app added are listed: an entry counts as
  the app's only when its id is one the app logged adding, so a book you
  deleted and added again by hand is yours. Tick **Also show books I
  added myself** to add your own entries too; without
  it the server moves none of them. Not wanted books are left out.
- Every listed book has a tick box. Untick any you put on their edition on
  purpose. One move takes up to 1,000 books; a longer list has its first
  1,000 ticked, and the rest show up the next time you look.
- A book whose entry has no edition at all is listed apart and not moved:
  it isn't confirmed that Hardcover lets an entry's edition be cleared, so
  **Put back** couldn't restore "no edition". You can pick its audiobook
  edition on Hardcover yourself.
- Moving changes only your library entry, and the reads that were on the
  old edition; reads you put on another edition stay there. Hardcover's
  catalog is never touched, so the token needs no extra scope.
- Moves run one book at a time on the import queue's worker, after any
  waiting imports, and wait out a running sync. A book whose edition you
  changed on Hardcover after the preview, including one you moved to the
  audiobook edition yourself, is left alone with nothing to put back. So
  is a book whose linked audiobook edition changed after you confirmed.
- Before its first write a move saves the reads it will move. If the app
  stops part way, or Hardcover answers with an error, the move picks up
  from what Hardcover shows instead of starting over or claiming it's
  done. A move where a read didn't go across shows **Needs attention**,
  with **Retry** and **Put back**; **Clear finished** and
  **Stop** leave it alone.
- Each move is logged as it goes. **Put back** moves the reads it moved,
  then the book, back to the edition it had, unless you've picked another
  one since; if it stops part way, pressing it again finishes. **Remove
  from my library** puts it back too, and still lists any read you added
  yourself among what it deletes, even one the move put on the audiobook
  edition.
- A book whose audiobook isn't on Hardcover, or isn't linked to your
  Audible copy, stays under **Audiobook editions to add**. Once it's
  added there, **Find books to fix** picks it up.

### Fix read dates

Hardcover dates a read it adds for a Read book with the day of the write,
so books synced before this fix may show the sync day instead of when you
finished them. **Fix read dates** on the **Needs you** page lists the reads
the app added on books Audible shows as finished, whose dates are the sync
day, with each date as it is on Hardcover and as it would be. Nothing is
selected or changed until you choose reads and press **Update on
Hardcover**, at most 1,000 at a time.

- The finish date becomes Audible's finish date, or none when Audible
  has none. A start date that is the sync day is always removed: Audible
  never says when a listen started.
- Only reads the app added change. Reads you added yourself, and any date
  that isn't the sync day (one you set), are left as they are.
- Some reads are listed under **Needs manual review** and never changed
  here: books you started again after the app added them, books Audible
  shows you listening to again, books whose Audible finish date is after
  the day they were added (it may be from a later listen), and reads whose
  start date (one you set) would come after Audible's finish date.
- Changes run one read at a time on the import queue's worker. A read
  whose dates changed on Hardcover after the preview, or that moved to
  another book, is skipped. So is a read that already has the new dates
  before the app writes them: you set them, so there is nothing to put
  back.
- Each change keeps the dates it replaced. **Put back** restores them,
  unless you've changed the read's dates since. When Hardcover doesn't
  answer whether a change landed, it shows as **Checking**: the app asks
  again a couple of minutes later, Clear finished leaves it, and Put back
  still works. Choosing a read again never replaces a change already made;
  put it back first.
- **Stop remaining changes** cancels the changes that haven't started.
  Changes already made stay.

Dates are calendar days in the container's time zone, set with `TZ` in
its environment (for example `TZ=America/Los_Angeles`; UTC when unset).
Audible's finish timestamp, and every date a sync or a fix writes, are
read in that zone, so a book finished late in the evening keeps that
day.

When a sync can't set a new read's dates (Hardcover errors, or doesn't
list the read yet), it saves the change and the next sync tries again, up
to 10 times. It only replaces a date that is empty or the day of the
original write, so a date you set in the meantime stays. The Fix read
dates section shows how many are waiting.

The web UI refuses import requests made by other sites' pages, so a page
you visit can't use your token to write to Hardcover.

To try this before it's released, use the image built from the
`hardcover-metadata` branch, `ghcr.io/<owner>/audible-hardcover-sync:hardcover-metadata`,
where `<owner>` is the account whose Actions built it. A package pushed
from a fork starts out private: pull it after `docker login ghcr.io` with
a token that can read packages. Point it at a copy of your `/data` folder
to keep your current install's state as it is.

The import needs a token with the `write:catalog:append` scope, which the
**E-reader / sync client** preset may not include. Without it the button
says so and nothing changes; create a token that adds that scope and save
it under Setup.

## Finished books

When a sync marks a book finished on Hardcover, you get a message with a
link to rate it there. Books finished more than 7 days ago and books that
already have a rating are left out. Turn it off under **Notifications →
Finished books**.

## Sync behavior

- **Matching priority.** The sync matches on ISBN/ASIN exactly first,
  checking both Hardcover's edition records and its Audible links, and
  keeps the audiobook edition that carries the ASIN. Otherwise it falls
  back to a confidence-scored fuzzy match, searching Hardcover by title
  and author, then by title alone. Every listed author counts. A subtitle
  like "A Novel" on one side only doesn't count against a match; one that
  names something else, like "The Complete Trilogy", does, and two books
  with the same series prefix and different subtitles don't match. The fuzzy threshold is set under
  **Setup → Preferences**: Strict (0.95, default), Medium (0.75) or Loose
  (0.55). The edition chosen for each book is remembered, including books
  matched by hand.
- **Existing entries only move forward.** If a book is already in your
  Hardcover library, its status is never downgraded and Read or Did Not
  Finish entries keep their status:
  - A book you read in print and marked Read will NOT be downgraded to
    Currently Reading when you start the audiobook on Audible.
  - A rating you set on Hardcover will NOT be overwritten by your Audible
    rating.
  - A finish date you set manually on Hardcover will NOT be overwritten.
  - For a book that is Currently Reading on Hardcover, progress is moved
    forward to match Audible on each sync (never lowered). When Audible
    says you finished it, it becomes Read with your Audible finish date;
    its rating is left as it is.
  - Want to Read is moved up once you start listening: to Currently
    Reading (with progress) while you listen, or to Read (with your Audible
    finish date and rating) if Audible says you finished it. If the entry
    has no reads yet and isn't set to an audiobook edition, it is switched
    to the book's audiobook edition on Hardcover, when there is one. Custom
    lists the book is on are left as they are.
  - Books that are Currently Reading, Read or Did Not Finish keep their
    edition. On a print or ebook edition, progress is set in pages: 50% of
    a 400-page book is page 200.
  - Re-listens add a new read. When a book is Read on Hardcover and you
    start it again on Audible (back at 10% or less), or start the audiobook
    of a book you read elsewhere, the sync adds a new read to the entry,
    keeps its progress moving forward, and finishes it when Audible does.
    The entry stays Read. Progress synced to Hardcover from other apps
    (Kobo, CWA) never starts a re-listen.
- **New entries get.** When a book is not already on Hardcover, the sync
  inserts it with:
  - Status (Read for finished, Currently Reading for in-progress).
  - The audiobook edition (matched by Audible ASIN, falling back to any
    edition with audio duration).
  - The finish date from Audible's listening history (finished books only),
    set on the read itself, with no start date: Audible doesn't record when
    you started a book. When Audible has no finish date the read has none,
    rather than the day of the sync.
  - Your Audible star rating (if you've rated the book on Audible).
  - Listening progress (in-progress books), from Audible's percent complete
    and the length of the Hardcover edition (its running time, else its
    pages), or Audible's runtime when Hardcover has neither.
- **Rate limiting.** Throttled requests (HTTP 429) are retried with
  exponential backoff for read operations (searches, lookups), but
  mutations (inserts/updates) are NOT retried to prevent duplicate
  entries.

## Development

```bash
go test ./...                                  # backend
cd internal/webui/frontend && npm ci && npm test   # web UI
npm run build                                  # rebuild the embedded UI (commit dist/)
npm run screenshots                            # regenerate the README screenshots
npm run diagram                                # redraw assets/how-it-works.mmd as SVG
```

Releases: push a `v1.2.3` tag. GoReleaser publishes the binaries and
changelog, and the image workflow pushes the matching version tags.

The screenshots use made-up data (public-domain books, placeholder
accounts) served by a mocked API, so no real library ever ends up in the
repo.

## License

MIT — see [LICENSE](LICENSE).

## Third-party licenses

See [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md) for a full list of
vendored source and dependencies with their licenses.

