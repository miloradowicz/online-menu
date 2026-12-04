# Online Menu

Digital menu boards: Android TVs in stores show static menu pictures, managed in a web admin GUI.
A Go server with PostgreSQL pushes changes to the TVs.

| Document | Contents |
|---|---|
| [docs/SPEC.md](docs/SPEC.md) | The full record of requirements and decisions |
| [IMPLEMENTATION_PLAN.md](IMPLEMENTATION_PLAN.md) | Proofs of concept, milestones, tasks, acceptance criteria |
| [CLAUDE.md](CLAUDE.md) | Working guide for Claude Code |

## Layout
Folders are created when the first task needs them.

| Folder | Contents |
|---|---|
| `docs/` | Specification |
| `api/` | OpenAPI definitions of the admin API and the TV API |
| `server/` | Go server, the offline CA tool (`cmd/ca`) and the TV simulator (`cmd/tvsim`) |
| `web/` | React admin GUI |
| `tv/` | Android TV app |
| `deploy/` | Docker Compose, Caddy, backup and setup notes |
| `poc/` | Proofs of concept, not production code |

## Status
Design complete; implementation is starting (see the plan).

**Never commit** keys, keystores, `.env` files or anything from the server's secrets folder.
