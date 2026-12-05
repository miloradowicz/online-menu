# P1.1 — Go side of mutual TLS

Proof of concept for `IMPLEMENTATION_PLAN.md` §3, P1.1. Not production code; standard library only.
It is the server the Android side (P1.2) connects to.

## Run
```
go test ./...                                   # the done criteria, with Go test clients
go run . -hosts localhost,192.168.1.10          # TV listener on :8443; add the address the TV uses
```
Flags: `-addr` (default `:8443`), `-hosts` (names and IP addresses in the server certificate),
`-dir` (default `pki/`, ignored by Git), `-heartbeat` (default `30s`), `-log` (default
`pki/logs/server.log`), `-status` (status line interval, default `10m`), `-apk` (the APK offered for
self-update, default the P1.2 debug build). For the TV's server checks in P1.2:
`-chain normal|tv-intermediate|four`, `-leaf-start` ("not before" relative to now, default `-1h`)
and `-leaf-validity` (default 2 years).

## Log
Written to the console and appended to `pki/logs/server.log`, one `key=value` line per event, local
time to the millisecond. `tv=` is the TV's code from its client certificate (`-` without one).

| `msg` | When | Tells |
|---|---|---|
| `conn open` / `conn closed` | each TCP connection | how long it lasted, TLS version, protocol, TV, number of requests |
| `request` | each request when it ends (an accepted event stream logs its own lines) | method, path, status, size, time taken, TV; the answer of a refused request (`403 revoked`) |
| `stream open` | an event stream is accepted | TV, streams it has open; after an absence: `away=` and why the previous stream ended |
| `stream closed` | it ends | how long it lasted, heartbeats sent, `reason=`: ended by the TV or the network (a `conn closed` at the same moment = the connection), a failed send (TV unreachable), revoked, record deleted |
| `TV not back` (WARN) | a TV has had no stream for 2 minutes | since when, why the last one ended |
| `status` | every `-status` | per TV: streaming for how long, or how long without a stream |
| `server address missing` (WARN) / `server address back` | an IP address from `-hosts` disappears from this machine / returns (checked every 10 s) | the addresses the machine has instead |
| `http: TLS handshake error …` (WARN) | a handshake fails, e.g. a rejected client certificate | the TLS error |

Without traffic from a TV for a minute the server pings its HTTP/2 connection; no answer within 15 s
closes it, so a TV that dropped off the network appears in the log within about 75 s.

The CA is created on the first start and kept in `pki/`; `pki/root.pem` is the root to build into the
P1.2 app. The server certificate is issued afresh on every start. TV records are kept in
`pki/records.json`, so a restart keeps registered TVs.

## Endpoints
| Endpoint | Client certificate | Answer |
|---|---|---|
| `POST /v1/register` | none | `{"csr": base64 DER}` (EC P-256 only; PoC only: optional `validitySeconds`) → `{certificate, code, fingerprint}`. Signed at once: no approval step |
| `GET /v1/time` | none | `{"serverTime"}` |
| `GET /v1/state` | required | `{status, code, certificateExpiry}`; `401 certificate_required`, `403 unknown`, `403 revoked` |
| `GET /v1/events` | required | SSE: `heartbeat` at once and every interval, `{"serverTime"}`; `revoked`, then the stream closes |
| `POST /poc/revoke?code=ABCD-EFGH` | none | PoC only: revoke that TV's certificates (closes its streams) |
| `POST /poc/forget?code=ABCD-EFGH` | none | PoC only: forget them, as after restoring an old database (→ `unknown`) |
| `POST /poc/report` | none | PoC only: a plain-text report from the P1.2 app, saved in `pki/reports/` |
| `GET /poc/apk/version` | none | PoC only: `{versionCode, sha256}` of the APK on offer (from the build's `output-metadata.json`); `404 no_apk` / `no_version` |
| `GET /poc/apk` | none | PoC only: the APK, with its SHA-256 in `X-Apk-Sha256` |

Every response carries the server time in the `X-Server-Time` header.

## Result (2026-12-04)
All done criteria pass (`go test`, 13 tests). What the handshake answers, as the client sees it:

| Client certificate | Result |
|---|---|
| none | handshake succeeds; only register and time work, other endpoints `401 certificate_required` |
| valid, from either TV intermediate | accepted |
| expired | handshake fails: `tls: expired certificate` |
| from an untrusted CA | handshake fails: `tls: unknown certificate authority` |
| issued by the server intermediate | handshake fails: `tls: unknown certificate authority` |
| from a TV intermediate, without client-auth usage | handshake fails: `tls: bad certificate` |
| valid but revoked / not on record | `403 revoked` / `403 unknown` |

- The server sends exactly leaf + server intermediate; the client verifies leaf → server intermediate → root.
- Go's standard library is enough: `VerifyClientCertIfGiven` with the two TV intermediates as client
  CAs gives the specified behaviour without custom verification code.
- Observation: Go sends a distinct TLS alert for an expired client certificate. The TV still judges
  expiry by server time (SPEC §9.11); the alert is only an extra signal, to look at in P1.2.
