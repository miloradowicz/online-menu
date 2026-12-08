# Proofs of concept

Each folder answers one question from `IMPLEMENTATION_PLAN.md` §3 before the main application relies on
the answer.

- **Not production code.** It is written to prove a point, with only the tests needed for that.
- **One question per PoC**, with pass criteria in the plan. The result (pass, or what failed) is written
  into `docs/SPEC.md` as a finding.
- **A failure goes back to the user** for a decision before any milestone that depends on it.
- Pieces that work well are **rewritten properly, with tests,** in their milestone, not copied over.
- Generated keys and certificates stay out of Git (`.gitignore`).
- **PoC apps on the TVs** (agreed 2026-12-05); `p1-tv/` shows how:
  - **update themselves**: they learn of a newer build from the PoC server, install it and restart, with
    nobody pressing anything. The only exception is a confirmation Android insists on: the first update
    after a USB install, and on some models every update (`Update.kt`);
  - **follow the spec's network rules**: everything starts and reconnects by itself, with backoff and
    jitter, and nothing is polled (SPEC §1.4, §10.5);
  - **can be driven from the PoC server**: every action that needs nobody looking at the screen runs
    remotely, results and reports included (`Control.kt`, `../p1-mtls/control.go`).

| Folder | PoC | Question |
|---|---|---|
| `p1-mtls/` | P1.1 — **passed** 2026-12-04 | Go side of mutual TLS: optional client certificate, two TV intermediates, record check, SSE heartbeats |
| `p1-tv/` | P1.2/P1.3 and P0 — **passed** 2026-12-08 (24 h run on the sample); also the P2 and P5 app, **passed** on both models | Android side: Keystore key, certificate request, client certificate, custom server check, SSE; P0's diagnostics, crash and exit-reason log, self-update from the PoC server |
| `p3-entra/` | P3 — **passed** 2026-12-08 | Entra sign-in with PKCE, the `roles` claim from two groups, roles after a group change, a rejected refresh told apart from a network failure |
