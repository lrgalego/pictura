# Pictura

Paste a script, get a comic. Pictura reads a story, designs the cast and
storyboards the pages with **GPT-6 Luna**, and draws every page with
**Muse Image** (`muse-image-1.0`), with the writer approving and adjusting
each step.

The workflow, one screen per step:

1. **Script** — paste the story, pick a look (comic, manga, storybook, cartoon, noir, pixel art).
2. **Characters** — every character gets an illustrator-ready description first, and a voice cast from their age and temperament (the narrator too); press play to hear any character say their line in any voice and pick another. Attach reference images (photos, sketches, outfits, props) to any character, upload a finished model sheet to use as-is, or reuse a character from another story; adjust the words, then draw the remaining sheets from the references. Afterwards adjust, redraw or edit any character.
3. **Pages** — the script becomes pages of panels with shots, settings, dialogue, captions and sound effects, one moment per panel with every line given to its real speaker in script order; the plan is then checked here against what a program can count (the page count, the panels on a page, two speakers and three balloons a panel, every quoted line in a balloon) and asked for once more when it breaks a rule. The page count follows the script's sentences and lines of dialogue, not its word count. Adjust one page or the whole plan.
4. **Comic** — pages are drawn with the character sheets as references so the cast stays on-model. Redraw any page with notes; download as PDF or a zip of PNGs.
5. **Read to me** — the finished comic is read aloud page by page, every balloon in its speaker's voice and the captions by the narrator, while a highlighter follows each word on the drawn page (the balloon being read is spotlit; on phones the page zooms in to follow it). Tap a balloon to hear it again; pages turn by themselves.

Signing up creates a disabled account parked on a "waiting to be enabled"
page; an operator enables it (see below). Accounts keep a library of stories
to revisit and iterate on, and a **cast
registry** across stories: when a new script names a character you already
have, the casting step suggests reusing them (look, references and finished
sheet are copied, no redraw needed), and any character from another story can
be picked by hand. "Your cast" lists every distinct character and the stories
they appear in.

## Run it

```sh
make dev            # generate templ code, serve on 0.0.0.0:8080 (Makefile.local)
./bin/server --host 0.0.0.0 --port 8787 --data ./data   # or any port
```

Flags: `--host`, `--port`, `--data` (SQLite database + generated images,
default `./data`), `--env-file` (default `.env`), `--fake-ai` (offline
placeholder provider, no API calls), `--health-check`.

The Meta Model API key is read from `META_API_KEY`, which `make dev`
resolves from 1Password for the life of the process through the committed
`.env.dev.tpl` (an `op://` reference, never a value). Running the binary by
hand works the same way:

```sh
op run --env-file=.env.dev.tpl -- ./bin/server --host 0.0.0.0 --port 8787 --data ./data
```

In production `shipyard deploy` resolves `.env.production.tpl` the same way
and streams the value to the machine. Both resolve through a 1Password
service account granted the `pictura` vault, whose token `shipyard setup`
writes once to the git-ignored `.op-token`, so nothing ever prompts. Without a key the server starts in
placeholder-art mode so the whole workflow can be exercised for free.

Optional: `META_TEXT_MODEL` / `META_IMAGE_MODEL` override the model ids.

Every text step (reading the script, the cast, the world, the storyboard,
the voice casting, the lettering and the sounds of each drawn page) is done
by **OpenAI** (GPT-6 Luna at low reasoning, with OpenAI's prompt cache off,
as a script is planned and a page read once): `OPENAI_API_KEY`, resolved in
development from `op://pictura/openai-dev` by `.env.dev.tpl`. Without it Muse
Spark (`muse-spark-1.3`) does them. When OpenAI fails twice, Claude Haiku 5.5
on **OpenRouter** stands in (`OPENROUTER_API_KEY`, low reasoning, only hosts
that do not keep what they are sent), asked in its own way: with a few notes
closing the prompt where its answers slip, and for a page for its word boxes
in pixels. Without that key the step fails. Meta keeps the drawing and the
balloon finding. A long story's storyboard takes Luna about
50 seconds and 0.6 cents, Haiku about two minutes and 2 cents.

Voices come from **ElevenLabs** (Meta's Model API has speech-to-text but no
speech synthesis): `ELEVENLABS_API_KEY`, resolved in development from
`op://pictura/elevenlabs-api-dev` by `.env.dev.tpl` (a restricted key: text
to speech, voices read, forced alignment, models, user). The default model
is `eleven_v4_turbo`: it acts every line and tag we checked as `eleven_v3`
does, about twice as fast, half a credit per character instead of one, and it performs vocal
tags eleven_v3 sometimes left near silent. `ELEVENLABS_MODEL` overrides it
(e.g. `eleven_v4`, the full model, at one credit per character).
Without a key, or with `--fake-ai`, voices are placeholder tones, one per
word, timed like real speech. Production resolves its own key,
`op://pictura/elevenlabs-api`, through `.env.production.tpl`. Both keys
belong to one account on the free plan (10k characters a month, no
commercial use), so real use needs a paid plan.

How a page is read aloud (`internal/pipeline/lettering.go`, run by the
`narrate` job when the whole book has been drawn, or when the reader asks):
the drawn page, not the storyboard, is the truth, since the image model
sometimes letters what the plan did not ask for. GPT-6 Luna reads the
lettering in reading order with who says each line (checked against the
script) and rough word boxes; SAM 3.1 boxes every "speech bubble" and
"caption"; inside each box the ink is split into rows and words by the gaps
between glyphs, guided by what was read, which gives pixel-exact word
boxes. A sound-design pass (Luna again, looking at the page) then
splits each line into speech, vocals the speaker performs (a yawn, a growl,
a gasp: ElevenLabs audio tags in the speaker's own voice, since "Yaaawn" read
literally comes out as "Yon!") and sound effects of the world (stomps,
POOF!, explosions: ElevenLabs' sound-effects model, 0.5–4 s, billed per
second). Each line is voiced once (ElevenLabs reports when every character is
spoken) and kept with its clip; ElevenLabs calls are retried on transient
failures, a line that is only a vocal falls back to the sound-effects model,
and a line that still cannot be made is recorded on the line and skipped —
the page still plays. The Comic step shows a "Try again" per page; the
opt-in **Sound studio** (a switch on the Comic step) lists every line of a
page with its audio, status and reason, to remake it or direct it in plain
words ("make it a frog croak, longer", "she whispers this"); redrawing a page re-reads only that page,
and changing a voice re-voices only that speaker's lines. The player
(`web/static/reader.js`) moves the highlight from the audio clock.

## Images

Every generated image and upload goes through one blob store
(`internal/blob`): files under `<data>/images` by default, or a Cloudflare
R2 bucket when `R2_ACCOUNT_ID`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`
and `R2_BUCKET` are set. On R2 the browser fetches images through
short-lived signed URLs, so neither the VM nor the tunnel carries the bytes.
The database only ever holds names.

A garbage collector reclaims superseded art: after every job, and once at
startup, images no character sheet, page or reference points at any more are
deleted. Redrawing a sheet or a page therefore frees the previous one.

Moving an existing installation to R2, once the bucket and token exist:

```sh
./bin/server --data ./data --migrate-blobs   # with the R2_* variables set; re-runnable
```

## Enabling accounts

There is no admin screen yet. The server binary doubles as the switch; run it
against the data directory:

```sh
./bin/server --data ./data --list-users
./bin/server --data ./data --enable-user lucas
./bin/server --data ./data --disable-user someone
```

In production the same image runs as a one-off container on the box:

```sh
shipyard ssh 'cd /opt/pictura && sudo docker compose run --rm --no-deps server --data /data --enable-user lucas'
```

## Layout

| Path | What |
|---|---|
| `cmd/server` | the binary: flags, `.env` loading, provider selection |
| `internal/store` | SQLite (modernc, pure Go): users, sessions, stories, characters, pages, jobs, images |
| `internal/meta` | Meta Model API client: chat completions with JSON schema, image generations/edits, SAM 3.1 segmentation |
| `internal/elevenlabs` | ElevenLabs text to speech with per-character timestamps, grouped into words |
| `internal/pipeline` | prompts, schemas and the `AI` interface; `sounds.go` the sound-design pass (speech / vocal tags / sound effects); `fake.go` is the offline provider; `voice.go` the voice catalog, casting and the `Speaker` interface (`fakevoice.go` offline); `lettering.go` reads a drawn page's lettering into word boxes (`fakeletters.go` letters the placeholder pages to match) |
| `internal/jobs` | background runner: one job per story, concurrent image drawing, progress for the UI |
| `internal/pdf` | minimal PDF writer (one JPEG page per comic page) |
| `web` | routes, auth, handlers; `web/views` templ pages; `web/static/app.css` the brand theme |

The UI is [htmx-ds](https://github.com/lrgalego/htmx-ds) with a custom theme
(`pictura` light/dark bound to the default `light`/`dark` slugs so the
toggle works with no picker). Long model calls run in the background; step
panels poll every two seconds while a job runs and stop when it is done.

## Test

```sh
make test          # unit + handler tests, no network, no browser
make cover-check   # the same suite through shipyard's coverage gate (floor: 85%)
make test-e2e      # main flows in a real Chromium via playwright-go
```

Nothing in the suite calls the Meta API. `internal/meta/metatest` is a
stand-in server built from responses recorded against the real endpoints
(`testdata/*.json`, with the multi-megabyte image payloads replaced by a
2x2 PNG); the client tests assert on the exact requests it receives. Every
other layer runs on the offline `pipeline.Fake` provider. The web tests wrap
it in a gate that can hold model calls open, so "still working" states are
tested deterministically instead of racing a job that finishes instantly.

`e2e/` (build tag `e2e`) drives signup and login, the whole script → cast →
sheets → storyboard → comic flow with dialogs, uploads, lightboxes and the
PDF download, reusing characters across stories, uploading a finished sheet,
and a mobile overflow check. It self-bootstraps the Chromium driver on first
run.

## Deploy

Built and operated with [shipyard](SHIPYARD.md). The machine, registry and
hostname in `shipyard.toml` are placeholders until deploy is configured.
