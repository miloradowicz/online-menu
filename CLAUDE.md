# Online TV Menu — working guide

Digital menu boards: about 300 Chinese off-brand Android TVs, each showing one static menu picture
full-screen; a Go server with PostgreSQL; a React admin GUI behind Caddy.

## Where things are
- **`docs/SPEC.md`**: the **only full record** of every requirement and decision. Read the relevant
  section before working on a part (map below). Never contradict it silently.
- **`IMPLEMENTATION_PLAN.md`**: proofs of concept, milestones, tasks, acceptance criteria.
- Planned layout (folders are created when the first task needs them): `api/` (OpenAPI), `server/`
  (Go; `cmd/ca`, `cmd/tvsim`, `cmd/devsecrets`, `cmd/fakeidp`), `web/` (React), `tv/` (Android), `deploy/`
  (production's Compose file and deploy), `compose.yaml` at the root (development only; its secrets
  in `dev/`, ignored), `poc/` (proofs of concept, not production code), `.github/workflows/` (CI and
  deployment).

## Working rules
- **Code only for tasks the user has approved**, one task or PoC at a time; don't build ahead.
- **A later decision wins, but point out every conflict** with an earlier one (what it overrides)
  before recording it. Decisions go into `docs/SPEC.md`, including the decision log (§15) and open
  points (§17); update this file only when its rules, layout or map change.
- **Batch spec edits**: record decisions when a topic is finished, not after each one.
- **Warn about every spec or guide change**: whenever `docs/SPEC.md` or this file changes, the reply
  that changes it says so in a warning in CAPITALS and in red (a `diff` code block whose lines start
  with `-`), naming the sections changed.
- **Commit only when the user asks.** Commits go to `dev`; `release` changes only through a pull request
  from `dev` (a ruleset enforces it). The pull request deploys the system (server, GUI, `deploy/`) to
  staging when it changed, and its merge to production; the app is released by uploading its APK
  (§14.1).
  The repository is **public**: nothing secret or personal goes into it.
- **Ask** about genuinely ambiguous requirements; don't invent answers.
- **Small, separately testable increments**; no abstraction or folder before a task needs it.
- **Testing**: one concept (PoC or task) at a time, never two in parallel. A check that has to run on
  several devices runs on all of them **at the same time**, not one device after another.
- The spec's tables are the tests: operation reference (§6.7), TV reactions (§10.6), start-up states
  (§11.5).

## Invariants that must never be broken
- **The server decides, the TV follows.** The TV deduces nothing from names or rotations; "changed" =
  download, prepare, then swap; drops only on the server's signal. The TV reports facts about itself
  (resolution, display path, permissions, screen state with its durations, home app, app version, an
  update waiting for confirmation) and stores or compares nothing about them; the server compares. Its caches (image files with their hashes, prepared pictures) only
  save work: whether to reuse one is a local decision. So is how it draws under the "automatic" display
  path: video layer or normal view, by its capabilities and by whether its interface already runs at
  the display size; it reports the path and why (§11.7). So is skipping the reinstall right after
  registration when Android already lists the app as its own installer (§11.12). Exceptions: the TV's own certificate renewal
  and expiry, and the time endpoint (§10, §11).
- **Unstable networks are normal** (hard requirement): everything reconnects by itself, a dropped
  connection loses nothing, and no feature depends on the network being up at a given time (§1.4).
- **Server time only** on the TV: the server chain is checked by expiry only, never "not before",
  never against the TV's clock (§9.3, §9.4). The one other date check compares certificates with each
  other: no server certificate older than the newest one accepted (§9.3).
- **Only certificates on record** are accepted; "revoked" and "unknown" are explicit answers (§9.2).
- **The production APK signing key never changes**; production's offline keys (root CA, server
  intermediate, signing key) never touch the server, GitHub or server backups (§11.15, §3.8). Staging
  has its own CA and signing key (§14.6).
- **The admin API never sends finished text**: `{code, params}` only; every text exists in English,
  Russian and Kyrgyz (§11.13, §12.14).
- **History is append-only** with id + name snapshots, kept forever; no foreign keys from it (§8).
- **Images are served as uploaded**; the TV rotates and scales (§7).
- **Customers see neutral texts**; no Android ID or internal terms on TV screens except the
  registration screen (§11.7).

## Technology (details: SPEC §14)
Go (stdlib `net/http`, oapi-codegen, pgx + sqlc, goose, go-oidc), PostgreSQL, React + TypeScript (Vite,
Mantine, TanStack Query, i18next), Kotlin Android 11+ (Compose, OkHttp, DataStore, Bouncy Castle),
Docker Compose with Caddy, GitHub Actions + GHCR. Line endings LF.

## Spec map (`docs/SPEC.md`)
| § | Topic |
|---|---|
| 1–2 | Overview, scale, principles, starting point; glossary |
| 3 | Architecture, containers, network, storage (bind mounts), server config, backups, certificate journal |
| 4 | Users, roles (Entra, P1 tenant), permissions table, sign-in and sessions, CSRF and headers |
| 5 | Domain model: entity rules (UUIDs, names, lengths), each entity's fields |
| 6 | Archive, delete, move, assign; **§6.7 operation reference** (who, requires, history, events); §6.8 update plans (pending changes, releases) |
| 7 | Image sizes, upload validation, slots, placeholder sets, size classes and serving, thumbnails |
| 8 | History log: actions, entry fields, cascades, snapshot references, viewing |
| 9 | Private CA, TV-listener TLS, server checks, server time, registration, Android ID, re-key, dismissal, renewal, expiry, revocation, threat model |
| 10 | TV ↔ server protocol: endpoints, SSE events, re-check, conditional downloads, reconnect, **§10.6 TV reactions**, reports, versioning |
| 11 | TV app: runtime, permissions, persistent state, **§11.5 start-up**, screens and texts, renewal, visibility, updates, languages, setup, signing key |
| 12 | Web GUI: conventions, login, Dashboard, every page, pickers, language selector |
| 13 | Operations: certificates and keys, backup, clock, accepted risks, setup outline |
| 14 | Technology choices: repository, server, database, GUI, TV app, deployment, testing |
| 15 | Decision log: superseded and rejected alternatives (don't re-propose rejected ones without a new reason) |
| 16 | Deferred to implementation |
| 17 | Open points (O12: backup tool and destination) |
