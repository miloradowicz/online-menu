# P3 — Entra sign-in with app roles

Proof of concept for `IMPLEMENTATION_PLAN.md` §3, P3 (SPEC §4.1, §4.3). Not production code: one
in-memory session, plain HTML, on `localhost` only. The Go server runs the authorization code flow
with PKCE (go-oidc, `golang.org/x/oauth2`), verifies the ID token, reads the `roles` claim, and runs
the token refresh (the role re-check) on demand.

## Entra setup (once, in the Entra admin center)
Needs someone who may create app registrations, groups and users, and assign groups to apps.
1. **App registration** → New: name e.g. "Online Menu P3", **single tenant**, redirect address platform
   **Web**: `http://localhost:8090/callback`.
2. **Certificates & secrets** → New client secret → copy its **value** (shown only once).
3. **App roles** → create two, allowed member types **Users/Groups**:
   - display name "Menu manager", value **`MenuManager`**;
   - display name "Admin", value **`Admin`**.
4. **Groups**: two security groups, e.g. "Online Menu P3 Menu managers" and "Online Menu P3 Admins".
5. **Enterprise applications** → the same app → **Users and groups** → Add assignment: each group to
   its role (this is what needs Entra ID P1). In **Properties**, leave **Assignment required** at
   **No**: a user in neither group must still get in, to see the "Not authorized" page (SPEC §4.1).
6. **A test user** that may be disabled during the test (not a real person's account), first in the
   Menu managers group only.
7. **API permissions**: the default delegated `User.Read` is enough; `openid`, `profile`, `email` and
   `offline_access` are asked for at sign-in. Grant admin consent if the tenant doesn't let users consent.
8. Copy `.env.example` to `.env` here and fill in the **tenant ID** (the GUID, not the domain name: the
   issuer is checked against it), the **application (client) ID** and the secret value. `.env` stays out
   of Git.

## Run
```
go build -o p3entra.exe . && .\p3entra.exe
```
Open `http://localhost:8090` and sign in. Actions, from the page or from this machine:
```
curl http://localhost:8090/status                                   # the session as JSON (no tokens)
curl -X POST http://localhost:8090/refresh                          # refresh now: the role re-check
curl -X POST "http://localhost:8090/refresh?simulate=offline"       # the same through a dead network
```
A refresh error is sorted as SPEC §4.3 wants: an OAuth error answer (`invalid_grant`, with its AADSTS
code) is a **rejection** and the session would end at once; no answer, or a 5xx / 429 answer, means
Microsoft **can't be reached** and the session is kept.

## Test procedure (pass criteria in the plan)
1. Sign in as the test user (Menu managers only) → `roles` `[MenuManager]`, role MenuManager.
2. Add the user to the Admins group → wait a few minutes (Entra's replication) → Refresh → `[Admin,
   MenuManager]`, role Admin. Remove the user from both groups → Refresh → no roles, "session would end:
   in neither group". Sign in again as that user → role "not authorized".
3. Put the user back in a group, sign in → Refresh, simulated offline → "can't reach Microsoft, session
   kept".
4. Disable the user (Block sign-in) → Refresh → "rejected, session would end at once" with
   `invalid_grant` and its AADSTS code (expected AADSTS50057, account disabled). Enable the user again.
