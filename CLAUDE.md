# Online Menu — project context

Digital menu boards. Three parts:
1. **Android TV app** — shows a static menu image full-screen.
2. **Server** — API, database, image storage.
3. **Web admin GUI** — manages franchises, stores, TVs, image-slots.

Status: planning and design **finished** (2026-12-04); implementation not started. **Do not write code
until the user explicitly says so.**
When a later decision conflicts with an earlier one, the later one wins — but always point out
the conflict to the user (what it overrides) before recording it.

**Full specification: `docs/SPEC.md`**: every case, derived rules, the per-operation reference
(history entries, SSE events), the technology choices (§14), the decision log and the open points
(**O12**: backup tool and destination). This file is the condensed version; keep both in sync.

## Hierarchy & common fields (AGREED)
Franchise → Store (exactly one franchise) → TV (exactly one store; the TV record has a **store** field,
its franchise is derived from the store). Image-slots and placeholder sets belong to a franchise.

- **Franchise, store, image-slot and TV each have a `name` field** and an optional `description`.
- **All entity IDs are UUIDs** (never reused — required for history-log snapshot references).
- **Names are unique** (case-insensitive, **full Unicode case folding** incl. Cyrillic — also for
  name search) within their scope: franchises globally; stores and slots
  within their franchise; TVs within their store. Archived entities count; revoked and expired TV
  records don't. Moves are checked too: on a clash, the **Move dialog lets you change the name** in
  the same step (logged as `renamed`), as does the un-archive dialog.
- **Moving a store to another franchise** is allowed; it **unassigns the slots of all its TVs**.

## Image uploads (AGREED) — applies to slot images and placeholder images
- Formats: **JPEG and PNG only**.
- Dimensions must **exactly** match one of the listed sizes (see Images below); anything else is rejected.
- Max file size **20 MB** (APK uploads: 200 MB, see "App updates").
- Dimensions are checked from the **file header before decoding** (a crafted file can't exhaust
  memory), on the **stored pixels**. Also rejected: JPEGs with a non-default **EXIF
  rotation**, **CMYK** JPEGs (often not decodable on Android), **animated** PNGs.
- **PNGs with transparency** are accepted; transparent areas are shown as **black** on the TV and in
  GUI previews / thumbnails.

## Placeholder (AGREED)
- Placeholders are **entirely optional**. Each franchise can have up to **two placeholder sets**:
  one **landscape**, one **portrait**, each treated like an image-slot of that orientation.
- Within a set: **1080p required** (the set exists only with it), 768p / 720p optional.
- A set can be **removed entirely** (TVs of that orientation fall back to the text screen);
  optional sizes can be removed individually.
- Removing a set creates an **empty-set version** in its register; the Placeholder tab keeps showing
  a removed set's **Versions** with **Rollback**, so the set can be restored. Empty-set versions
  themselves have **no Rollback** (listed as "Set removed"; **Remove set** does that).
- Each set has its own **image version register** (whole-set snapshots) with **rollback**, and the
  same fallback / rollback / remove warnings as slots.
- Uploaded and managed by managers and admins; shown on the franchise page's **Placeholder** tab
  (one row of size cards per orientation).
- Served with the same selection rules as slot images; rotated by the TV.
- Cached on the TV and pushed via SSE like the menu image (see TV updates).
- Shown when the TV has **no slot assigned**, its **slot is archived**, the **TV itself is archived**,
  or its menu image **hasn't been downloaded yet**.
- Old files of a placeholder set are kept until the **franchise** is deleted (also after the set is
  removed), so its versions can still be rolled back.
- If the franchise has **no placeholder** for the TV's orientation, the TV shows the **text
  fallback** (see "TV screen states").

## TV screen states (AGREED)
- The server sends the TV its **display info** — **rotation, TV language, TV name, store name,
  franchise name** — **upon registration** and **whenever any of them changes** (TV renamed / rotated /
  language changed / moved to another store, store renamed / moved to another franchise, franchise
  renamed).
- The TV **stores the display info persistently** (survives reboots) and uses it to rotate images,
  draw text upright, and fill the diagnostic overlay / text fallback — also while offline.
- Neutral status texts (don't expose the architecture):
  | Case | Text |
  |---|---|
  | No slot assigned | "No menu assigned" |
  | Assigned slot archived | "Menu archived" |
  | TV archived | "Display inactive" |
  | Slot assigned, image not downloaded yet | "Loading menu…" |

  **Precedence**: if the TV is archived, "Display inactive" is shown regardless of its slot's state.
- The TV also **persists its assignment state** (slot assigned / none / slot archived — this is also
  where "slot archived" is kept; there is no separate flag) with the display info, so the right text survives reboots while offline ("Loading menu…" until the first download
  succeeds; retried via the normal reconnect / re-check).
- **Placeholder shown** → a **diagnostic overlay** in the **bottom-right corner**: small text on a
  contrasting background so it stands out, containing franchise, store, TV name and status text.
  **No Android ID** in the overlay (not handed out to every customer).
- **No placeholder** → **full-screen text fallback** with the same information (franchise, store,
  TV name, status text) — **no Android ID** either. The Android ID is shown only on the
  **registration screen** (and in the GUI's TV detail page).
- **Registration screen**: shows the registration code; the **Android ID** below it in a smaller font.

## TV status in the GUI (AGREED)
- **Online / offline** (based on the SSE connection) and **last seen** time.
- **Certificate expiry** date.
- **Slot state**, two distinct cases (GUI labels; the TV shows neutral texts, see "TV screen states"):
  - **"No slot assigned"** — registered without a slot, manually unassigned, or automatically
    unassigned (store change, orientation change, store or slot moved to another franchise).
  - **"Slot archived"** — the assigned slot was archived without unassigning it first.
- A slot is **optional at registration**, and a manager or admin can **unassign** a TV's slot later.
- **Menu visible / hidden / screen off**: the TV reports whether the menu is on screen, or the TV's
  screen is off (standby); shown with the connection, e.g. "Online · menu hidden (another app open)",
  "Online · screen off".
- **App version**, and whether the **"Display over other apps"** (auto-start: yes / no) and
  **"Install unknown apps"** permissions are granted — reported with **every re-check** (the TV stores
  and compares nothing; the server compares and updates its record).

## Image-slots (AGREED)

### Attributes
| Attribute         | Notes |
|-------------------|-------|
| id                | UUID |
| franchise         | owner; slot is shared across all stores of the franchise |
| name              | e.g. "Burgers board" |
| description       | optional |
| orientation       | landscape \| portrait — **locked at creation**, cannot be changed |
| status            | active \| archived |
| version           | bumped on every image change (upload, replace, remove, rollback) |

"Created" / "Last changed" (time + user) are not stored fields: the GUI shows them on the detail pages
of franchises, stores, slots and TVs, read from the history log (first entry, and the latest entry
**made by a person** — automatic System entries such as renewals don't count; for TVs, "Created" =
`registered`).

No scheduling: a slot shows one fixed set of images, changed by hand.

### Images
Each slot holds images in its own orientation only, one per size:

| Size  | Landscape | Portrait  | Required |
|-------|-----------|-----------|----------|
| 1080p | 1920×1080 | 1080×1920 | yes      |
| 768p  | 1366×768  | 768×1366  | optional |
| 720p  | 1280×720  | 720×1280  | optional |

No TV exceeds 1080p.

### Assignment to TVs
- A slot can be assigned only to TVs in the same franchise whose rotation matches its orientation.
- TV rotation is a flag set by a manager or admin (the TV can't detect it; the **server tells the TV**
  its rotation): 0° / 180° → landscape, 90° / 270° → portrait.

### Serving
- The TV reports its **resolution** — the one **the app can actually draw at** (many TVs draw apps below
  the physical panel, e.g. 1080p on a 4K panel) — at registration and with **every re-check**; the
  server stores it on the TV record and updates it when it differs (optionally, Android's
  display-change notification triggers an extra re-check).
- The server picks the image by **size class**: the TV's panel resolution maps to a class by its
  **shorter side** (≤ 720 → 720p, ≤ 768 → 768p, anything larger → **1080p**, regardless of
  orientation), and the server serves the **smallest available class ≥ the TV's class** from the TV's
  slot (720p → 768p → 1080p). A **4K** TV (e.g. reporting 3840×2160) is in the 1080p class and scales
  the image up itself; no fallback warning for it.
- Panels that aren't exactly 16:9 (e.g. 1024×768, 1280×800): the TV **fits the image with black
  bars** — never crops or stretches.
- The server serves images **upright, as uploaded**; the only server-side image processing is
  making thumbnails (history entries and GUI previews).
- The **TV app rotates** the image to its rotation (0/90/180/270, received from the server), and
  **downscales** if needed; shown full-screen.
- A rotation change within the same orientation (0° ↔ 180°, 90° ↔ 270°) needs no new download —
  the TV just re-renders the cached image.

### Moving a slot
- A slot can be **moved to another franchise**; it is then **unassigned from all TVs** it was assigned to
  (each logged as `slot_unassigned`, caused by the move).

### Image version register & rollback
- Each slot (and each franchise placeholder) has an **image version register** — separate from the
  history log. Every upload / replace / remove / rollback creates a **version** entry: reference to the image
  file(s), date, user. The slot's `version` points to the current one.
- Old image files are kept (until the slot itself is deleted) so versions can reference them.
- The GUI can **roll back** to a previous version; the rollback creates a new version.
- Shown in a **Versions** tab on the slot / placeholder page (thumbnails per size, date, user, Rollback).

### Archiving
- Archiving a slot that is assigned to TVs is allowed; those TVs then show a **placeholder**.

### Deleting
- Same logic as franchises: an archived slot can be deleted only when **no active TV is still
  assigned to it**. Expired TVs don't block (revoked TVs already have their slot cleared); the Delete
  tooltip names the blocking TVs.
- A TV stops blocking when it is **archived**, **assigned another active slot**, or **unassigned**.
- On deletion, the slot is **cleared from the archived (and expired) TVs** still pointing at it (each logged as
  `slot_unassigned`, caused by the `deleted` entry); when un-archived they show "No menu assigned".
- See "Archiving & deletion" for the global rules.

## History log (AGREED)
Separate from the image version register. Records changes to franchises, stores, TVs, slots,
image changes of slots and placeholders, pending requests and dismissed devices, certificate events
(registration, renewal, replacement, revocation, expiry) and app uploads.

### Logged actions
| Action | Applies to | old → new |
|---|---|---|
| `created` | franchise, store, slot (TVs use `registered`; placeholder sets start with `image_uploaded`). Slot creation also logs `image_uploaded` (1080p, with thumbnail), caused by `created` | — |
| `archived` / `unarchived` / `deleted` | all | — |
| `renamed` | all | old name → new name |
| `description_changed` | all | old text → new text |
| `moved` | store (→ another franchise), TV (→ another store), slot (→ another franchise) | old parent → new parent |
| `slot_assigned` | TV | old slot (or none) → new slot |
| `slot_unassigned` | TV | old slot → none |
| `rotation_changed` | TV | e.g. 0° → 90° |
| `language_changed` | TV | e.g. System default → Кыргызча |
| `registered` | TV (references the request code; name, store, rotation and language are part of this entry — a slot set at registration is logged as `slot_assigned`, caused by `registered`) | — |
| `revoked` | TV (by an Admin; also when caused by deletion) | — |
| `certificate_expired` | TV (system, when the expiry date passes) | — |
| `certificate_renewed` | TV (system, automatic renewal) | old cert expiry → new cert expiry |
| `certificate_replaced` | TV (re-key request approved by a manager / admin) | old cert code → new cert code |
| `app_uploaded` | app (APK, by an Admin) | previous version → new version |
| `dismissed` / `undismissed` | pending request / device | — |
| `request_expired` | pending request | — |
| `image_uploaded` | slot, placeholder | none → new version (size added) |
| `image_replaced` | slot, placeholder | old version → new version |
| `image_rolled_back` | slot, placeholder | current version → restored version |
| `image_removed` | slot (optional sizes), placeholder | old version → new version (size removed; thumbnail of the removed image) |
| `placeholder_set_removed` | placeholder | removed set (orientation) |

**Thumbnails**: at upload, the server makes **one ~320 px thumbnail** (long side) of **every uploaded
file** (each size of slot and placeholder images). The same thumbnail is the **GUI preview** (slot list,
Versions tab, serving info, slot picker, image cards; full images are loaded only when one is opened)
and the **history entry's** thumbnail. **Image entries** point to the thumbnail of the **new** image
(for `image_removed`: of the removed image; for `image_rolled_back`: the **1080p** of the restored
version); the entry records which size. Thumbnails are stored **separately** from slot images and are
**not deleted** with the slot, so the log keeps a visual trace after the slot and its version register
are gone. (The version register remains the source for rollback.)

Cascaded effects are logged **one entry per affected entity**, linked to the triggering entry via
`caused_by_entry_id` (e.g. store archived → each TV archived; store/slot moved → each TV `slot_unassigned`).

### Entry fields
| Field | Notes |
|---|---|
| id | entry id |
| timestamp | UTC |
| action | see above |
| entity_type / entity_id / entity_name | subject (snapshot) |
| franchise_id / franchise_name | owning franchise (snapshot); empty for franchise entries |
| store_id / store_name | owning store (snapshot), for TV entries |
| user_id / user_name | Entra object ID + display name at the time; a fixed **"System"** user for automatic actions (`certificate_expired`, `certificate_renewed`, `request_expired`, automatic deletion of revoked records) |
| caused_by_entry_id | triggering entry for cascades; empty for direct actions |
| old_value / new_value | snapshots (id and/or text) |
| image_size | image entries only: 1080p / 768p / 720p (+ orientation for placeholders) |
| thumbnail | image entries only: reference to the stored thumbnail of the new image |

### Snapshot references
- **No hard database links** — every reference stores id + name snapshot, so entries survive deletion.
- At display time the GUI **resolves ids**:
  - live entity → link to its page + **current** name; if renamed since, show both
    (e.g. "Store 'Downtown #12' (now 'Uptown #12')");
  - deleted entity → snapshot name marked *deleted*, no link.
- Applies to every reference in the entry (subject, franchise, store, user, old/new values).

### Viewing
- **History tab** on each entity's detail page; franchise and store pages have an
  "include stores/TVs/slots" toggle.
- **Global History page** with filters: entity type, franchise, store, action, user, date range,
  name search (finds deleted entities via snapshots). Only place to see deleted entities' history.
- Optional "Recent activity" box on the Dashboard.

## TV authentication & registration (AGREED)
Certificate-based (mutual TLS, server-side CA).

### Registration
1. On first launch the TV generates a key pair + certificate request. All TV keys (registration and
   renewals) are **EC P-256**, generated in the **Android Keystore** (non-exportable, usually
   hardware-backed), **without Keystore validity dates** (they'd be checked against the TV's clock);
   clearing app data / reinstalling deletes them (→ re-key flow).
2. The TV contacts the server; an unknown TV's request is logged as **pending**.
3. While pending, the TV shows a short code on screen (prefix of its **public-key fingerprint** — there
   is no certificate yet): **8 Base32 characters** (A–Z, 2–7, upper case) in two groups, e.g.
   `ABCD-EFGH`. The GUI shows the same code next to each pending request so the user can match
   request ↔ physical TV. The **cert code** of a registered TV is formed the same way.
4. A manager or admin registers the TV by **signing its certificate** and setting name, description,
   store, rotation, language and (optionally) slot.
5. The TV picks up the signed certificate and authenticates with it from then on.

### Lifetime & renewal
- Certificates are valid **180 days**.
- Renewal is due from **day 90** (90 days before expiry). The **TV keeps track of it itself**, from its
  certificate dates and **server time** (see below); it then generates a new key pair and sends a new
  request. The server doesn't announce renewal.
- The server **signs renewals automatically** if the TV authenticated with an active (valid,
  unrevoked) certificate. Logged as `certificate_renewed` (System user).
- Once the TV first connects with the **new** certificate, the server **rejects the old one** from
  then on.
- **Only certificates on record are accepted**: per TV the server keeps the **current** certificate
  and at most **one pending renewal** (signed, not yet used), identified by **fingerprint**. A valid
  CA signature and expiry date alone are not enough.
- **Lost replies**: if the TV never receives its renewed certificate, it simply asks again; the newly
  signed one **replaces** the pending renewal, and the earlier one is forgotten — rejected like an
  unknown certificate (harmless anyway: its key was already replaced).
- A TV whose certificate has **expired must register anew** (back to the pending flow) and is
  **set up from scratch** as a new TV (store, rotation, slot); nothing is carried over from its old record.
- **Server side**: the TV record is marked **expired automatically** when the certificate's expiry date
  passes (even if the TV never connects again). The old record is **kept, marked expired** (greyed out
  in the GUI). Expired is a **final state**, distinct from archived: it can't be un-archived or renewed;
  it can **only be deleted** (Admin).
- **Server time**: every server response (incl. the registration endpoint and SSE heartbeats)
  carries the **server's current time**; it's trustworthy because the connection is authenticated
  against our root. The TV judges its certificate dates against **server time**, never its own clock
  (which may be wrong after a power cut or when network time is blocked).
  - The TV judges expiry / renewal **only when it has a fresh server time**; until then (e.g. starting
    up while the server is unreachable) it just shows its cached content.
  - **Last known server time**: stored persistently on the TV and only ever moves forward; before the
    first contact it starts at the **APK's build date**. The TV checks only the **expiry ("not
    after")** of the server's certificate chain against it (not its own clock), so a wrong TV clock
    can't break the connection before the TV learns the server time. **"Not before" is ignored**: the
    lagging time would make a newly issued server certificate look "not yet valid" and lock TVs out.
    Authenticity comes from the signature chain to the built-in root, not from the dates.
  - **Public time endpoint** (no client certificate, not counted in the registration rate limit): when
    its main connection fails, the TV asks it for the time. If the server is reachable but the TV's
    certificate is expired by that time, the TV re-registers (an expired certificate is rejected in
    the handshake, which would otherwise look like a network error).
  - The **server host's clock must be synced via NTP**.
  - **Accepted risk**: if the server clock ever jumped far **ahead**, TVs would treat their
    certificates as expired and re-register, and their last known server time would stay in the
    future (possibly rejecting the real server certificate later; recovery = reinstalling the app).
    Considered unlikely with NTP; no TV-side safeguard.
- **TV side**: the TV **decides itself** whether its certificate has expired. The **server treats
  expired certificates as invalid** (rejected in the TLS handshake) and never sends an "expired"
  reason. If expired, the TV **clears all its data** (cached menu image and placeholder, display info,
  flags, key pair, certificate) and **registers automatically** like a fresh TV (new key pair, request,
  code on screen) — no "Register" button.
- A **pending** key pair + request is persisted on the TV across reboots: after a reboot the TV
  resumes with the same key pair, request and on-screen code (no duplicate pending entries).

### Revocation
- An Admin can revoke a TV's certificate; a revoked TV can no longer connect or renew.
- The server's record of a revoked TV is **kept, marked revoked** (greyed out in the GUI) **until its
  certificate's expiry date** — so the TV keeps getting the answer **"revoked"** (stop, "Register"
  button). Without the record the certificate wouldn't become valid again (only certificates on record
  are accepted), but the TV would get **"unknown"** and silently re-register into Pending.
  Revocation (and a re-key) **discards any pending renewal**; the record is kept until the **latest
  certificate ever issued to it** has expired. At that point the record is **deleted automatically** (logged as `deleted` by the system). Revoked records can't
  be deleted manually before that. If the TV registers again, it is set up as a new TV.
- Revoked is a **final state**, distinct from archived (can't be un-archived or renewed).
- On revocation the TV's **slot reference is cleared** (logged as `slot_unassigned`, caused by the
  `revoked` entry).

#### TV-side handling
- The TV must **detect revocation** and distinguish it from an ordinary network failure — both via the
  SSE "certificate revoked" event and via the server's explicit **"revoked"** answer on connect (see
  "Network & TLS" → certificate checks).
- On revocation the TV **does not reconnect** (exception to the general reconnect rule). It **clears
  all its data** (cached menu image and placeholder, display info, assignment state, archived flag,
  key pair, certificate) except a persistent **"revoked" flag**.

#### Start-up behaviour
| State on start-up | Behaviour |
|---|---|
| Fresh (no data, no revoked flag) | Goes straight to registration (generate key pair, send request, show code). |
| Certificate expired (judged against fresh server time — only once the server is reachable; until then the TV shows its cached content) | Clears all data, then goes straight to registration like a fresh TV. |
| Revoked flag set | Shows a **"Register"** button; nothing is sent until it is pressed. |
| Pending request exists | Reuses the persisted key pair/request/code. If the revoked flag is set, the "Register" button is shown first and pressing it re-sends the **same** request. |
| Dismissed (server refuses the request) | Shows "Registration rejected" + code; stops sending until the next app start. |
| Registered, no flags | Shows the cached menu image (or placeholder / text fallback per persisted assignment state; "Loading menu…" if assigned but not yet downloaded), connects via SSE, re-checks state. |
| Registered, "archived" flag | Shows the placeholder / text fallback with "Display inactive"; connects, re-checks state. |
| Registered, assignment state "slot archived" | Shows the placeholder / text fallback with "Menu archived"; connects, re-checks state. |

- The revoked flag **survives reboots**. Pressing "Register" does **not** clear it; only a
  **successful registration** (a manager or admin signs the certificate) clears it.

### Device identity, pending requests & dismissal
- Each TV sends its **Android ID** (`Settings.Secure.ANDROID_ID`) with every registration request.
  It survives reinstalls and app-data clears (reset only by a factory reset). Since Android 8 it is
  tied to the app's signing key: **the APK signing key must never change** (keep it safely backed up),
  or every TV gets a new Android ID. The server **stores the
  Android ID and device model for every registered TV**; for **dismissed** devices the **Android ID** (identifies them) and the **device model** (for display) are stored.
- Pending requests carry the **Android ID, device model, Android version, panel resolution** and the
  **network address** they came from.
- **Pending TV ↔ server via SSE** (no client certificate needed; normal TLS, TV verifies the server
  against the built-in root CA):
  1. The TV sends its registration request to the registration endpoint; the server returns a
     **request ID**.
  2. The TV opens an **SSE stream for that request ID** on the registration endpoint.
  3. The server pushes **"approved"** (with the signed certificate) or **"dismissed"**; the TV closes
     the stream and proceeds (connect with the new certificate / show "Registration rejected").
  4. Same heartbeat and reconnect-with-backoff rules as the main SSE connection; an open stream
     counts as **contact**.
  5. Whenever the stream is (re)opened, the server **immediately sends the current outcome** if the
     request was already approved or dismissed (so a TV that was offline at that moment still gets it).
  - Anyone could open a stream for someone else's request ID — harmless: the certificate is useless
    without the TV's private key, and "dismissed" reveals nothing.
  - **Max 20 open pending streams per network address.**
- **Requests are self-reported**: Android ID, model, resolution and key can all be forged. The defence
  is the **human code check** against the physical TV. (No hardware key attestation.)
- **Android ID rules**:
  1. At most **one active or archived TV** per Android ID.
  2. **Revoked and expired** records may share an Android ID with anything.
  3. At most **one open request** (pending or re-key) per Android ID: a new request with a
     **different key** replaces the old one; one with the **same key** is the TV reconnecting to it.
- **Re-key request** — a request whose Android ID belongs to an **active or archived** TV. A genuine TV
  only sends one after **losing its key pair** (app data cleared / app reinstalled; a factory reset
  gives a new Android ID and shows up as a new pending device).
  - **Not** listed as pending; shown on that **TV's detail page** ("A device with this Android ID is
    requesting a new certificate — code ABCD-EFGH").
  - A manager or admin checks the code on the physical TV and clicks **"Replace certificate"**: the
    server signs the new key, the old certificate is rejected from then on, and the **record stays the
    same** (name, store, rotation, slot, history). **Device model and resolution are refreshed** from
    the request. Logged as `certificate_replaced`.
  - **Disabled while the old TV is online** — a genuine re-key can't still be online with the old
    certificate, so the request must be forged or cloned. "Online" here = a connection with the old
    certificate is **open right now** (no 5-minute grace period).
  - On the TV it is **indistinguishable from a pending registration** (same request ID + SSE stream;
    nothing else happens on the TV — no flags, no message). The existing TV record isn't touched.
  - Expires after **7 days** without contact (logged as `request_expired`); **can't be dismissed**.
  - Listed under Dashboard → **Needs attention** while waiting.
  - Also allowed on **archived** TVs (maintenance, not an edit — exception to "frozen"); the TV stays
    archived.
  - If the old record is **revoked, deleted or expires** meanwhile, the request **moves to the Pending
    tab** (the TV's stream stays open, the code stays the same).
- Pending requests **expire after 7 days** without contact from that TV.
- **Dismiss (= reject)**: managers and admins can dismiss a pending request. Dismissal is
  **permanent per Android ID**: the server stores dismissed devices and refuses further requests from
  them until an **Admin un-dismisses** it. The TV is told **"dismissed"** (so it can show
  "Registration rejected"), but the request is **not listed as pending and not logged again**.
- A dismissed TV shows **"Registration rejected"** plus its code and stops sending requests; it
  **retries on the next app start** as usual (and is refused again while still dismissed).

## TV updates & offline behaviour (AGREED)

### Push via Server-Sent Events (SSE)
- Each TV keeps an SSE connection open to the server (authenticated by its client certificate).
- Events sent to a TV:
  - **image changed** — upload / replace / remove / rollback in the TV's slot
  - **assignment changed** — different slot assigned / unassigned
  - **display info changed** — rotation, TV language, TV name, store name or franchise name changed
  - **slot archived** — TV switches to the placeholder
  - **slot un-archived** — TV switches back to the slot's image
  - **placeholder changed** — franchise placeholder uploaded / replaced / removed (size or whole set) / rolled back,
    **or the TV's placeholder set changes**: the TV (or its store) moves to another franchise, or its
    rotation changes across orientations. The TV fetches the new one and swaps it in when complete
    (see "Getting the image").
  - **TV archived / TV un-archived** — see "TVs and archiving"
  - **certificate revoked** — server closes the connection
  - **app update available** — see "App updates"
- The server sends a **heartbeat every ~30 s** (carrying server time); if none arrives, the TV treats
  the connection as dead.
- No safety-net polling.

### Reconnect
- The TV **must reconnect** when the connection dies (except after revocation — see above), with increasing backoff
  (≈ 1 s, 2 s, 5 s, 10 s, then every 30–60 s) **plus random jitter**, to avoid all TVs hitting a
  restarting server at once.
- **Download jitter**: after "image changed" / "placeholder changed" the TV waits a random **0–60 s**
  before downloading; after "app update available" a random **0–10 min**.
- After reconnecting, the TV re-checks its archived state, slot state, display info and the **latest
  app version**, then runs the **conditional downloads** of its menu image and placeholder (covers
  events missed while disconnected).

### Offline / caching
- The TV caches the last downloaded **menu image** and **placeholder image** on the device and keeps
  showing the appropriate one while the server is unreachable, including after a reboot.
- Both are updated the same way (SSE event + conditional download after the re-check on reconnect).

### Getting the image
- **Re-check** (on every (re)connect and after every SSE notification): the TV asks for its state —
  archived, slot state, display info, latest app version (no image information). The server
  identifies the TV by its client certificate. SSE events are **notifications**, not pointers to
  files.
- **Conditional download**: images are identified by the **SHA-256 hash** of the exact file (computed
  once at upload). The TV asks for **"my menu image"** sending the hash of its cached file
  (`If-None-Match`); the server refuses if the TV is archived, has no slot or its slot is archived;
  otherwise it picks the TV's slot, current version and size class and answers **"not modified"**
  (304) if the hash matches, else the file as uploaded with its hash (`ETag`). "Do I need a new file?"
  and the download are one request — no race with an upload in between.
- **Hashes, not version numbers**: versions are counted per slot / set and can coincide (slot A v3 →
  slot B v3 would be missed). Version numbers stay in the version register and the GUI.
- The TV writes the download to a **temporary file**, **verifies it against the hash the server sent**,
  and swaps it in only when complete and correct — a broken download never replaces a working menu.
  Failed downloads are retried with the usual backoff.
- **Changing vs dropping** — the server decides; the TV never deduces anything from names or
  rotations:
  - **Changed** (new version, another slot, changed placeholder — also another franchise's or
    orientation's placeholder after a move / rotation change): the TV downloads the new file, swaps it
    in, then discards the old one. The old image stays up until the new one is complete.
  - **Dropped** only when **nothing replaces** it; the server's message itself is the instruction (no
    separate "drop"): "assignment changed → none", "TV archived", "slot archived" → drop the menu
    image; placeholder answer **"none"** (set removed / no set for the new franchise or orientation) →
    drop the placeholder.
  - Offline TVs get the same signals from the download answers on reconnect ("not modified" = keep,
    new file = change, "none" / refused = drop).
- The placeholder works the same way via its own request (never refused for slot reasons).

## TV app runtime (AGREED)

### Running on the TV
- **No device owner mode, no kiosk lock**: Home and the TV's own (OEM) settings stay reachable.
- **Android app backup disabled**, so app data can't be restored onto another device (accidental
  clone).
- **Screen kept on** while the menu is shown (no permission needed). Some brands' own "auto power off
  without remote input" setting must be switched off once on the TV.
- Connection, downloads, reporting and timers run in a **foreground service** (high priority, no
  screen; Android keeps it alive while another app is on screen), so the TV stays **online** and
  keeps receiving updates while someone is in the settings. Declared with the foreground-service type
  **"special use"** (Android 14+ requires a type; Android 15 limits "data sync" to 6 h a day; special
  use has no limit, and Play review doesn't apply to a sideloaded APK).
- One-time permission per TV: **"Display over other apps"** (settings or adb). Android blocks
  background apps from bringing a screen to the front; this permission allows it, for:
  - **start on boot**,
  - **screen on** (wake from standby: many TVs wake to their home screen or last input; the service
    hears "screen on" and brings the menu up at once),
  - **restart after a crash**,
  - **returning to the menu 15 minutes** after it left the screen (timer in the service, cancelled if
    the menu comes back earlier).

  Without it everything else works, but someone must start / reopen the app by hand.
- The TV **reports "visible" / "hidden" / "screen off"** whenever Android signals a change: screen not
  on (Android's "screen off" / "interactive") → "screen off"; screen on but our screen not visible →
  "hidden"; else "visible". Hidden for **> 30 minutes** → Needs attention; **screen off doesn't
  count**, and the 15-minute timer is **paused** while the screen is off. (Brands differ: a TV that
  drops the network in standby goes offline instead.)
- A TV is online while it's on (or in a standby that keeps the network), has network, and the service
  runs. Powered off / suspended standby → offline (after the 5-minute grace period).

### App updates
- The **server distributes the APK**. An **Admin** uploads a new version on the **App updates** page;
  the server rejects it unless it has **our package name**, is signed with **our signing key**
  (fingerprint from server config) and has a **higher version number**. Max 200 MB. Logged as `app_uploaded`.
- The server pushes **"app update available"** via SSE (offline TVs see it on reconnect); the TV
  downloads the APK in the background while the menu keeps showing, and **verifies it against the
  hash the server sends with it** before offering it for installation.
- The TV shows a small **"Update available"** note in the **bottom-left corner** (the overlay's style;
  the overlay is bottom-right); Android's install dialog opens only
  when someone presses **OK** on the remote while the menu is on screen.
- Needs the one-time **"Install unknown apps"** permission per TV.
- After installing, the app restarts and reports its **app version**.
- **No rollback**: Android doesn't allow downgrades without uninstalling (which wipes the app's data);
  a bad release is fixed by uploading a newer one.
- GUI: TV list and detail show the app version; the App updates page lists uploaded versions and how
  many TVs run each. TVs running an outdated version for **> 7 days** → Needs attention.
- **Compatibility**: TV endpoints are **versioned** and the TV reports its app version with every
  request. The server stays **backward compatible** with older app versions (TVs that weren't updated
  yet, pending TVs); support for an old version is dropped only deliberately, once no TV runs it.
  No minimum-version cutoff.

### First-time TV setup (checklist)
1. Sideload the APK once (USB or adb).
2. Grant **"Display over other apps"** and **"Install unknown apps"**.
3. Switch off the brand's own auto power-off (if any).
4. Make sure the store network allows outbound traffic to the TV port (**8443**).
5. Open the app, note the code on screen, register the TV in the GUI (code check).

### App signing key
- Separate from the CA: a private key + **self-signed certificate** in a password-protected keystore,
  created once with **~30 years** validity.
- Used only to build release APKs — never on the server or the TVs. Kept **offline** with at least one
  **backup** in a separate place.
- **Must never change**: updates must be signed with the same key, and the Android ID depends on it.
  (Android 9+ key rotation is not used — unclear whether the Android ID survives it.)

## Users, roles & permissions (AGREED)
- Web GUI login with **Microsoft organizational accounts** (Microsoft Entra ID), **single tenant**
  (the user's organization only).
- **Two roles**, each assigned via its **own Entra group** (managed in Microsoft, not in the app):
  **Menu manager** and **Admin**. A user in both groups gets Admin rights.
- Both roles see **all franchises**, including archived entities.
- The user recorded in history entries (and so in "Created / Last changed") is the Entra identity.

| Action | Menu manager | Admin |
|---|---|---|
| View everything, incl. archived entities | ✓ | ✓ |
| Franchises & stores: create, edit | ✓ | ✓ |
| Image-slots: create, edit | ✓ | ✓ |
| Images: upload, replace, remove (optional sizes), rollback | ✓ | ✓ |
| Placeholder: upload, replace, remove (sizes or whole set), rollback | ✓ | ✓ |
| Pending TVs: register (sign certificate) | ✓ | ✓ |
| TVs: edit store, rotation, language, name, description | ✓ | ✓ |
| Assign / unassign a slot on a TV | ✓ | ✓ |
| Move a store (→ franchise), slot (→ franchise) or TV (→ store) | ✓ | ✓ |
| Archive / un-archive anything (franchises, stores, TVs, slots) | ✓ | ✓ |
| Pending TVs: dismiss (reject) | ✓ | ✓ |
| TVs: replace certificate (approve a re-key request) | ✓ | ✓ |
| App updates: upload APK | — | ✓ |
| Dismissed TVs: un-dismiss | — | ✓ |
| TVs: revoke certificate | — | ✓ |
| Delete anything (franchises, stores, TVs, slots) | — | ✓ |

## Archiving & deletion (AGREED — global rule)
- **Two-stage deletion**: an entity must be **archived** first; only archived entities can be **deleted**.
  Exception: **expired TVs** can be deleted directly (they can't be archived); **revoked TVs** are
  deleted automatically at certificate expiry.
- **Archived entities are ineligible for any new assignment** (e.g. archived slot can't be assigned to a
  TV, archived store can't receive TVs, archived franchise can't receive stores/slots).
- **Archiving cascade**:
  - Archiving a **store** also archives all its **TVs**.
  - Archiving a **franchise** does **not** cascade; if it has active stores/slots/TVs the GUI **warns
    but does not block**. Its children stay active and keep working.
  - Archiving a **slot** that is assigned to TVs is allowed; those TVs show the placeholder.
- **Un-archiving** is allowed for all entities and **never cascades** (e.g. un-archiving a store does
  not un-archive its TVs).
- **Archived entities are frozen** (read-only): only **Un-archive** and (Admins) **Delete** are
  available — no edits, moves, image uploads, rotation or slot changes. This includes an archived
  franchise's **placeholder** (its still-active TVs keep showing it; un-archive the franchise to
  change it). Only exception: **Replace certificate** on an archived TV (re-key).
- **Un-archiving under an archived parent** requires picking an **active parent** in the same step:
  a TV whose store is archived → an active store; a store or slot whose franchise is archived → an
  active franchise. The usual move rules apply (slots unassigned); logged as `unarchived` + `moved`.
  If the name clashes in the new parent, the same dialog lets you **change the name** (logged as
  `renamed`).
- **Deletion cascades**: deleting a **franchise** deletes its stores (and their TVs), its slots (with
  their version registers and files) and its placeholder sets; deleting a **store** deletes its TVs. Deletion is **blocked until all dependants are archived** (revoked / expired TVs
  don't block); if nothing blocks, it cascades. Revoked TVs whose certificates haven't expired yet
  are **kept as standalone revocation records** (outside the deleted hierarchy) until expiry, then
  deleted automatically. Their **store reference is cleared** (it is optional on the TV record) and
  the GUI shows "Store: *deleted*"; the TV's History tab still shows the old store/franchise names via
  the history log's snapshots. **Expired** TVs are deleted together with their store. Deleting a slot also deletes its image history incl. old files.
- **Deleting an archived TV revokes its certificate** immediately; the record is then shown as **"revoked,
  scheduled for deletion"** and removed automatically at certificate expiry. Logged as `revoked` by the
  Admin, noting "scheduled for deletion" (→ `slot_unassigned` if it had a slot), later `deleted` by the
  System user.

### TVs and archiving
- **Revoked** and **expired** TVs are **not** archived: each is a separate **final state** that can't be
  un-archived or renewed. (An archived TV, by contrast, still connects and renews automatically.)
  - **Expired**: can be deleted by an Admin directly.
  - **Revoked**: kept until the latest certificate issued to it has expired, then deleted automatically.
- Archiving an **active** TV does **not** revoke its certificate: it still connects, receives events
  and renews its certificate normally. It can be un-archived.
- An archived TV is **not served menu images** (requests refused) but **can** get its franchise's
  placeholder.
- When the server tells the TV it is archived (on connect, or via SSE event), the TV:
  - sets a persistent **"archived" flag** (survives reboots),
  - deletes its cached **menu image** (keeps the cached placeholder),
  - shows the **placeholder** (or the text fallback if there is none).
- On un-archive the TV clears the flag and resumes normal behaviour.
- A TV that is **offline** when it (or its slot) is archived keeps showing its menu until it
  reconnects, then catches up via the reconnect re-check.
- Archiving a **franchise** has **no effect** on its TVs.

### Slot archived (TV-side) — mirrors TV archiving
- The server **refuses to serve images of archived slots**.
- When the server tells the TV its slot is archived (on connect, or via SSE "slot archived"), the TV:
  - sets its persisted **assignment state to "slot archived"** (survives reboots),
  - deletes its cached **menu image** (keeps the cached placeholder),
  - shows the **placeholder** with "Menu archived" (or the text fallback).
- On "slot un-archived" the TV sets the assignment state back to "assigned", re-downloads the slot's
  image and shows it.
- If both the TV and its slot are archived, "Display inactive" takes precedence.

## Web admin GUI (AGREED)
Screens: Login, Dashboard, Franchises (with Placeholder tab), Stores, TVs, Pending registrations,
Image-slots, History, App updates (Admin only).

### Layout conventions (AGREED for now)
- App shell: top bar (app name, language selector, user + role menu); left sidebar nav: Dashboard, Franchises, Stores,
  TVs, Pending (count badge), Image-slots, History, App updates (Admins only).
- List pages: search, filters, "show archived" toggle, "+ New" button; rows open detail pages.
- Detail pages: breadcrumbs, header with actions (Edit / Move… / Archive / Delete), tabs below.
  Archived (frozen) entities show only Un-archive / Delete.
- Archived rows greyed out and hidden unless "show archived" is on.
- Times are stored in UTC and shown in the **viewer's local time zone**, formatted per the GUI language.
- **Optimistic locking**: every entity carries a revision number; a save based on an outdated revision
  is refused ("Changed by someone else — reload to see the latest version").
- Delete shown only to Admins; enabled only for archived entities whose dependants are all archived
  (tooltip explains otherwise), and for **expired** TVs. **Revoked** TVs have no Delete button
  (deleted automatically at certificate expiry).
- Related entities link to each other; warnings for side effects shown in confirmation dialogs
  (e.g. moving a store, archiving a franchise with active children).

### Dashboard (AGREED)
- **Franchise filter** (All / one franchise) narrows everything franchise-related. Pending
  registrations, re-key requests, CA expiry and outdated app versions stay visible regardless.
- **Summary cards**: Pending registrations, Offline TVs (of total), Needs attention,
  Certificates expiring ≤ 30 days (i.e. auto-renewal, due from day 90, hasn't happened; counts
  **active and archived** TVs, not revoked / expired) — each links to details.
- **Offline TVs** list: name, store, franchise, offline duration.
  A TV counts as **offline after 5 minutes** without an SSE connection (grace period for blips).
- **Needs attention** list (offline TVs are **not** included — they have their own card/list):
  - **active** TVs with no slot / slot archived;
  - slots whose TVs use a fallback size;
  - franchises with an **active** TV that has **no slot or an archived slot** while there's no
    placeholder set for its orientation (placeholders are optional: a franchise whose TVs all have
    active slots isn't flagged; "menu not downloaded yet" isn't counted — the server can't see it);
  - active stores / slots / TVs under an **archived franchise**;
  - **archived TVs still connecting** (online now or seen within the last 7 days) — the only entry
    about non-active TVs;
  - **active** TVs whose menu has been **hidden > 30 minutes** ("screen off" doesn't count);
  - **active** TVs running an **outdated app version > 7 days**;
  - TVs with a **waiting re-key request**;
  - **CA expiry**: server TLS certificate ≤ 60 days, TV intermediate ≤ 1 year, server intermediate
    ≤ 2.5 years before expiry;
  - **Entra credential expiry** ≤ 60 days (client secret: ≤ 2 years; expiry date kept in the server
    config; renewed manually — if it lapses nobody can sign in).
- **Recent activity**: last ~10 history-log entries, link to the full History page.
- **Live updates via AJAX**: data is fetched in the background (~every 30 s) and updated in place —
  no page reload.
- **No notifications** (no email / Teams): the Dashboard is the only place problems are surfaced.

### Login & sessions (AGREED)
- **Login page**: single "Sign in with Microsoft" button (Entra, own tenant); no local passwords.
  Language selector centred below the button (see "Languages").
  After sign-in → Dashboard or the originally requested page.
- **Not authorized page** for users in neither group: shows signed-in account, advises asking IT
  to be added to the appropriate group, Sign out button.
- **User menu** (top right): name, role, Sign out.
- **Flow**: the **Go server** does OpenID Connect (authorization code flow) with Entra. Entra tokens
  (JWT ID/access tokens, refresh token) are **kept server-side**; the browser only gets a secure,
  HTTP-only **session cookie**.
- **Session length 7 days**, **no inactivity sign-out**.
- **Sessions are stored in the database** (a server restart doesn't sign anyone out); Entra
  **refresh tokens are stored encrypted**, with the key in the secrets folder.
- **Authorization is enforced by the server** on every admin API call (role checks); hiding a button
  in the GUI is never the protection.
- **Security headers**: Content-Security-Policy; the GUI may not be embedded in frames on other sites
  (clickjacking).
- **CSRF protection** (web GUI only — the TV API uses client certificates, no cookies): the session
  cookie is **SameSite=Lax** (not Strict: the return from the Microsoft sign-in is a cross-site
  navigation; with Strict the cookie isn't sent and sign-in fails or loops), and every state-changing admin API call must carry a **CSRF token** known
  only to our GUI page.
- **Role re-check on each token refresh** (~hourly): role updated if changed; session ended if the
  user is in neither group. If Microsoft **rejects** the refresh (account disabled / deleted, token
  revoked), the session **ends at once**; if Microsoft **can't be reached**, the session is kept and
  the refresh retried.
- The two Entra groups are mapped to Entra **app roles** ("MenuManager", "Admin"); the server reads
  the token's `roles` claim.
- Tenant policies (e.g. Conditional Access) may still force earlier re-authentication.
- Sign-ins, sign-outs and access denials are **not logged** in the history log.

### Franchises (AGREED)
- **List**: name, description, counts of stores / TVs / slots, status; search by name;
  "show archived" toggle; "New franchise" button.
- **Create / edit**: name (required), description.
- **Detail page**: name, description, status; tabs **Stores**, **Image-slots**, **Placeholder**, **History**.
- **Actions**: archive / un-archive (warns if active children exist, doesn't block);
  delete (Admin only; blocked until all dependants are archived; cascades).

### Stores (AGREED)
- Fields: **name and description only** (no address, contact, store number).
- **Global store list** across all franchises, with a **franchise filter**, "show archived" toggle and
  name search; also shown as a tab inside each franchise. Columns: name, franchise, description,
  TV count, online/offline counts, status.
- **Create / edit**: name (required), description, franchise.
- **Detail page**: name, description, franchise, status; its **TVs** with their status; **History** tab.
- **Actions**:
  - move to another franchise (GUI warns that all its TVs' slots will be unassigned);
  - archive (cascades to its TVs) / un-archive (no cascade);
  - delete (Admin only; blocked until all dependants are archived; cascades to TVs, revoking them).

### Pending registrations (AGREED)
- **Pending tab**: code, **Android ID**, first seen, resolution, device model, Android version, network address;
  actions **Register** and **Dismiss** (managers + admins).
- **Register dialog**: hint to check the code on the TV screen; name, description, store,
  orientation picker, slot picker (optional), language ("System default" preselected), resolution
  (reported, read-only).
- **Dismissed tab**: code, Android ID, device model, date, dismissed by; **Un-dismiss** (Admin only).

### Image-slots (AGREED)
- **List**: preview thumbnail, name, franchise, orientation, sizes present (1080/768/720), TV count,
  status. Filters: franchise, orientation; name search; "show archived" toggle; "+ New slot".
- **Create**: franchise, name, description, orientation (note: cannot be changed later), and the
  **1080p image is required at creation** (a slot never exists without it).
- **Detail page** (header actions Edit / Move… / Archive / Delete*; tabs):
  - **Images**: one card per size (preview, dimensions, format) with Upload / Replace / **Remove**
    (Remove only for optional 768p/720p). Drag & drop; uploads rejected if not JPEG/PNG or wrong size.
  - **Versions**: version list with thumbnails, date, user, **Rollback**.
  - **TVs**: TVs the slot is assigned to (name, store, online status, size each TV gets).
  - **History**: the slot's history-log entries.
- **Versions are whole-set snapshots**: any upload / replace / remove creates a new version of the
  full set of sizes; rollback restores the whole set. Removing an optional size makes TVs that used
  it fall back to the next larger size.
- **Fallback warning**: shown (list + detail) when the slot is assigned to TVs whose resolution has
  no exact-size image (they get a larger one, downscaled).
- **Rollback / remove warning**: shown when rolling back to a version that **lacks a size currently
  used by a TV**, or when **removing** a size currently used by a TV (those TVs would fall back to a
  larger size).

### TVs (AGREED)
- **List**: columns name, store, franchise, rotation, slot (or "No slot assigned" / "Slot archived"),
  connection (online/offline, "menu hidden", "screen off"), last seen, cert expiry, app version. Filters: franchise, store, connection,
  slot state (all / assigned / no slot assigned / slot archived); name search; "show archived" toggle
  (also shows **revoked** and **expired** TVs). Inactive rows show their state: Archived / Revoked / Expired.
- **Detail page** (tabs Overview, History):
  - Display: rotation, language, slot (Change slot / Unassign), **serving info** (size, orientation, version,
    thumbnail of the image the TV currently gets).
  - Device: connection (+ menu visible / hidden / screen off), last seen, **resolution**, **Android ID**,
    **device model**, app version, permissions (auto-start, install updates), cert code, cert expiry,
    registered date + user.
  - **Re-key request** box when one is waiting (code, first seen; **Replace certificate**, disabled
    while the TV is online).
  - Description.
- **Resolution is reported by the TV** (at registration and with every re-check) — read-only in the
  GUI, never set by users.
- **Edit** (managers and admins): name, description, store, rotation, language, slot.
  - **Changing the store unassigns the slot** by default (TV shows "no slot assigned"); the dialog may
    optionally offer picking a new slot right away.
  - **Changing rotation across orientations** (0°/180° ↔ 90°/270°) also **unassigns the slot**;
    within the same orientation the slot is kept.
  - Slot picker offers only **active slots of the TV's franchise** matching its orientation.
- **Orientation picker** (registration + TV edit):
  - Always shows a **schematic TV** — bottom bezel, lit power LED, the text "TV" on the screen —
    drawn rotated for each option (no thumbnails).
  - Options arranged on a **clock dial**: 0° at 12 o'clock, 90° at 3, 180° at 6, 270° at 9.
  - Convention: **90° = image rotated 90° clockwise** (image top faces right).
- **Slot picker** (below the orientation picker):
  - Shows the **thumbnail** of the selected slot's current image.
  - On **orientation mismatch** (TV's orientation no longer fits the slot's): the thumbnail is
    **greyed out** and a warning **under the slot picker** states the mismatch and that the slot
    **will be unassigned** on save (e.g. "Orientation mismatch: 'Burgers board' is landscape, the TV
    is now portrait (90°). The slot will be unassigned when you save.").
- **Actions**: archive / un-archive (managers + admins); **revoke** and **delete** (Admin only).

## Languages (AGREED)
- **Both the web GUI and the TV app are multilingual**: **English, Russian and Kyrgyz**.
- All user-facing texts live in **translation files**, so further languages can be added later
  without code changes. The **admin API never sends finished text**: messages are **codes with
  parameters**, rendered by the GUI in the chosen language.
- **TV app**: each TV has a **language** setting edited in the GUI — **System default** (default),
  English, Русский, Кыргызча (many TVs don't offer Kyrgyz in their own settings). Sent as part of the
  display info (shown at once, persisted); logged as `language_changed`. "System default" follows the
  TV's system language; unsupported → **English**. Registration screens use the system language. No
  selector in the TV app itself.
- **Web GUI language selector** ("English", "Русский", "Кыргызча", each under its own name):
  - **Login page**: centred **below the "Sign in with Microsoft" button**, in the lower half of the
    screen (same on the Not authorized page, below Sign out). **Admin panel**: in the top bar, next
    to the user menu.
  - **Applied immediately**, without a page reload (texts, dates, number formats); unsaved form input
    is kept.
  - **Remembered per browser** (not on the server, not per account): works before sign-in, survives
    sign-out and session expiry.
  - **Default** until a choice is made: the browser's language; unsupported → English.
  - Any web font the GUI uses must cover the Kyrgyz letters **Ң ң, Ө ө, Ү ү**.
  - History content (names, descriptions, user names) isn't translated; action labels are.

## Tech stack & hosting (AGREED)

### Languages & storage
| Part | Choice |
|---|---|
| Android TV app | Kotlin, **Android 11+** |
| Server | Go |
| Web admin GUI | React |
| Database | PostgreSQL |
| Images | Server filesystem |

### Hosting & deployment
- Runs **on-premise or on a Linux VPS**.
- **Expected scale**: under two dozen stores, about a dozen TVs each (≈ 300 TVs) for the next 5 years —
  one Go server and one Postgres are ample.
- Docker **health checks** and an **automatic restart policy** for all containers; server logs go to
  standard output (collected by Docker), with **log rotation** set in Docker Compose for all
  containers (e.g. 10 × 50 MB) — Docker's default never deletes logs.
- **Docker Compose** with three containers: `server` (Go), `frontend` (web server serving the built
  React app), `db` (Postgres).
- **Bind mounts** for persistent data:
  - `/srv/online-menu/images` → server's image files, plus **thumbnails** and **uploaded
    APKs** in their own subfolders (covered by the same backup)
  - `/srv/online-menu/pgdata` → Postgres data
  - `/srv/online-menu/secrets` → **TV intermediate** CA key + server TLS cert/key (readable only by
    the server — its non-root user, mode 700, writable for the journal; the root and
    server-intermediate keys are **not** here — they're offline)
  - `/srv/online-menu/caddy` → Caddy's Let's Encrypt data (avoids re-issuing on container recreation
    and Let's Encrypt rate limits; not backed up)
- Backup = `pg_dump` + copies of the images and secrets folders. Backups contain the **TV intermediate
  key**, so they must be **encrypted and access-restricted**. **Tool and destination: open (O12)** —
  recommended tool restic; destination not chosen.
- **Schedule**: automated **weekly** backup; keep the last **8 weekly** copies and **one per month for a
  year**; test a restore once after setup and after major changes. (Restoring loses up to a week;
  renewals since then come back via the certificate journal if the secrets folder survived, otherwise
  those few TVs re-register.)
- The **offline keys** (root CA, server intermediate, app signing key) are backed up **separately and
  offline** — never together with the server backups.
- **Certificate journal**: the server appends every **issued, replaced and revoked** TV certificate
  (fingerprint, TV id, date) to an **append-only file in the secrets folder**. On start-up it
  **replays the journal** over the database (re-revokes what was revoked, accepts renewals the
  database doesn't know), so restoring an **older database backup** can't resurrect revoked
  certificates or lock out renewed TVs.
  - Limit: protects only when the database is restored but the secrets folder survives. If both are
    restored from the same backup, the journal is as old as the database.
- **Retention**: everything is **kept forever** — history log, thumbnails, old image versions (until
  the owning entity is deleted; thumbnails even beyond). No limits.

### Implementation technology (AGREED — details in SPEC §14)
- **Repository**: one private **GitHub** repo — `docs/`, `api/` (OpenAPI), `server/` (+ `cmd/ca`
  offline CA tool, `cmd/tvsim` TV simulator), `web/`, `tv/`, `deploy/`. **OpenAPI is the source of
  truth**: Go server types/interface and the GUI client are generated; the TV client is hand-written.
- **CI**: GitHub Actions; images to private **GHCR**, version-tagged; Dependabot. **No signing secrets
  on GitHub** — CI builds an unsigned APK, release APKs are signed by hand offline. APK version code
  from the release tag; server and app versioned separately.
- **Server**: stdlib `net/http` (no framework); **oapi-codegen**; **pgx + sqlc** (no ORM); **goose**
  migrations embedded, applied at start-up, forward only; config file in the secrets folder (incl.
  Entra credential) + env vars; `log/slog` JSON. `crypto/tls` (client cert optional in the handshake,
  required after it except registration/time); cert hot-reload; `crypto/x509` signing; journal = JSON
  lines, fsync. SSE: own hub, events **after commit**, closes connections on revoke/re-key/expiry.
  Entra: **go-oidc + oauth2** (not MSAL), explicit hourly refresh; refresh tokens AES-GCM. CSRF token +
  `http.CrossOriginProtection`. Uploads: header-only checks + own EXIF-rotation / APNG parser; files
  named by **UUID**, hash in DB; thumbnails pure Go (`x/image/draw`), JPEG. APK: avast apkparser /
  apkverifier (to verify; fallback `apksigner`).
- **PostgreSQL**: newest major, pinned. Names NFC-normalised; **`name_key`** = full case folding
  computed in Go, partial unique indexes per scope (TVs only `active`/`archived`). **UUIDv7** from Go;
  `timestamptz`; `revision` column for optimistic locking; FKs between live entities, none from
  history; history UPDATE/DELETE refused by a trigger; one operation = one transaction.
- **GUI**: TypeScript strict, **Vite**, **Mantine**, openapi-typescript + openapi-fetch, **TanStack
  Query**, React Router (filters in the URL), **i18next** + `Intl`, language in `localStorage`; system
  font stack; uploads pre-checked in the browser, XHR for progress; CSP: scripts self-only, inline
  styles allowed.
- **TV app**: Kotlin + coroutines, min API 30; **Jetpack Compose** (+ Compose for TV); one module, one
  explicit **state machine**; no Hilt; **OkHttp** (+ SSE add-on, own reconnect logic),
  kotlinx.serialization; **DataStore** + files; backup off; Android's own decoder. Keystore EC P-256;
  CSR via **Bouncy Castle**; key manager for mTLS; **custom trust manager** (chain to built-in root,
  exactly 3, server-intermediate role, expiry only vs last known server time). FGS "special use"
  (verify Android 15 boot-start limits); PackageInstaller. Hostname/port/root CA from a **deployment
  file outside the repo**; build date built in.
- **Containers**: `server` on **distroless** non-root with a `healthcheck` subcommand; `frontend` =
  official Caddy image + built GUI; `db` official postgres with `pg_isready`. `restart:
  unless-stopped`; shared log settings. Update = set version in `.env`, `docker compose pull && up -d`.
  Host: Docker + Compose plugin, NTP, firewall 443 / 8443 / SSH only.
- **Testing**: Go unit tests; DB tests on real Postgres (**testcontainers-go**, never mocked); the
  per-operation reference as **table-driven tests**; injectable clock + `testing/synctest`; fake OIDC
  provider (config only). **`tvsim`** for GUI dev, load tests (~300 TVs) and protocol checks. TV app:
  JVM tests (state machine, trust manager vs CA-tool test certs), emulator tests in CI (API 30 +
  latest), **manual per-release checklist** on real TV models. GUI: **Vitest** + Testing Library,
  **Playwright** end to end; CI check that all translations exist in en/ru/ky.

### Network & TLS
- **Admin browsers → frontend container** over HTTPS with a **Let's Encrypt** certificate.
  The frontend web server is **Caddy**: it obtains and renews the certificate automatically via the
  **TLS-ALPN check on port 443** — **no port 80**. All GUI access is HTTPS only; the GUI sends an
  **HSTS** header so browsers always use HTTPS after the first visit.
  The frontend's web server **proxies `/api/...`** to the Go server internally (single origin, no CORS).
- **TVs → Go server directly**; the **Go server terminates TLS itself** and verifies client
  certificates and revocation (no reverse proxy in this path).
- TVs use a **separate hostname** (e.g. `tv.example.com`) on a **separate port** (e.g. **8443**).
  Hostname + port are **built into the APK** (one build per deployment; a hostname, never an IP).
  Store networks must allow **outbound** traffic to that port.
- The Go server runs **two listeners**: the **admin API** (internal Docker network only, not
  published; reached via the frontend's proxy) and the public **TV listener**. Admin routes don't
  exist on the TV listener and vice versa. The host publishes only **443** (frontend) and **8443**
  (TV listener); the database stays internal.
- Connections **without** a client certificate are accepted **only for the registration endpoint**
  (pending / re-key requests) and the **public time endpoint**; every other TV endpoint requires a
  valid, unrevoked client certificate.
- **Certificate checks**, so the TV learns *why* it is rejected (a handshake failure would look like a
  network error):
  - The **TLS handshake** accepts any client certificate **signed by the TV intermediate and not
    expired**; expired certificates are rejected there.
  - The server then checks the **record** (current certificate or pending renewal, by fingerprint).
    Anything else gets an explicit answer: **"revoked"** or **"unknown"** (record missing, e.g. after
    a restore).
  - On **"unknown"** the TV behaves **like expired**: clears all its data and **re-registers
    automatically** — it reappears in Pending, or as a re-key request if a record with its Android ID
    still exists. (Can't be triggered by an attacker: only our server's answer causes it.)
  - The server **closes open connections** whose certificate has **expired**, been **revoked**, or
    been **replaced** by a re-key — an open TLS session would otherwise outlive those events.
- The registration endpoint is **rate-limited to 20 requests per minute per network address**, with
  at most **20 open pending streams** per address. Both are **server config settings** (default 20):
  raise them when stores share one outgoing address (central firewall / VPN — first rollout, or mass
  re-registration after a database restore). A TV refused by a limit treats it like a network error:
  retries with backoff, keeps showing its code.
- TV ↔ server TLS uses a **separate private CA**; the TV app trusts only this CA: the **root CA
  certificate is built into the APK**, and the server presents its full chain (server → server
  intermediate → root).

  | Item | Key location | Lifetime | Signs / notes |
  |---|---|---|---|
  | Root CA | **offline** | ~20 years | both intermediates; replacing it needs an app update |
  | Server intermediate | **offline** | ~5 years | only the server's TLS certificate; marked **server-auth only** |
  | TV intermediate | server (secrets mount) | ~5 years | TV certificates (registration, renewal, re-key); marked **client-auth only**; replace ≥ 180 days before expiry |
  | Server TLS certificate | server | **2 years** | renewed **manually** with the offline server intermediate; the server loads the new one from the secrets folder **without a restart** (TVs pick it up on their next connection) |
  | TV certificates | TV | 180 days | see "Lifetime & renewal" |

  - Both intermediates have **pathLen=0** (can't create further CAs).
  - **Replacing the TV intermediate**: during the overlap the server **trusts both** the old and the
    new one; the old one is dropped once the last certificate it issued has expired (≤ 180 days).
  - **TV-side check of the server**: chain valid up to the built-in root, **exactly** root →
    intermediate → server certificate, and that intermediate is **marked as the server
    intermediate** (by role, not by pinned key). Replacing the server intermediate therefore needs
    **no app update**.
  - A leaked **TV intermediate** can't impersonate the server (rejected by the role check); fix it
    server-side: replace the TV intermediate, TVs re-register.
  - Expiry warnings appear under Dashboard → Needs attention.
