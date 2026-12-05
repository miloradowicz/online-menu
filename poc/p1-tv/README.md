# P1.2 — Android side of mutual TLS (with P0's diagnostics)

Proof of concept for `IMPLEMENTATION_PLAN.md` §3, P1.2 and P0. Not production code: plain Android views,
no AndroidX, Kotlin, minimum Android 11. Talks to the P1.1 server in `../p1-mtls`.

## Build
Needs Android Studio's JDK and the Android SDK, and the P1.1 server's CA (`../p1-mtls/pki/root.pem`,
created when that server first starts).
```
set JAVA_HOME=C:\Program Files\Android\Android Studio\jbr
set ANDROID_HOME=%LOCALAPPDATA%\Android\Sdk
gradlew assembleDebug -PserverUrl=https://<PC address>:8443
```
The APK is `build/outputs/apk/debug/p1-tv-debug.apk` (debug-signed). It has the server address and the root
built in; rebuild after either changes.

## What it does
| Button | Does |
|---|---|
| Diagnostics | P0's facts: Android version, Android TV or not, Google services, Android ID, drawable and panel resolution, a Keystore EC P-256 test key and where it lives, the two permission screens, clocks |
| Register / Register (2 min) | Keystore key (if none) → certificate request (Bouncy Castle) → `/v1/register` → certificate stored in the Keystore entry. Compares the server's code with the TV's own. "2 min" asks for a short-lived certificate, to see an expired client certificate |
| Check state / Time | `/v1/state` (client certificate) / `/v1/time` |
| Delete key | Deletes the key and certificate |
| Stream on/off | SSE with a 75 s dead-connection timeout and reconnect backoff; counts heartbeats, failures and connected time |
| Overlay settings / Install settings | Opens the two permission screens |
| Send report | Diagnostics, stream statistics and the log to `/poc/report` (saved under `../p1-mtls/pki/reports/`) |

The server is checked by the custom trust manager (`Tls.kt`): exactly root → server intermediate → server
certificate, the intermediate's server-only role, and expiry only, against the last known server time.

## Test procedure (P1.3)
Server options in brackets, run from `../p1-mtls` with `p1mtls -hosts <PC address> …`.

1. Start the app → **Send report** (P0's facts).
2. **Register** → codes match, certificate stored → **Check state**: `HTTP 200`.
3. **Stream on** → heartbeats every 30 s. Stop the server for a minute, start it again → reconnects.
4. Revoke (`POST /poc/revoke?code=…`) → the stream gets `revoked` and stops; **Check state**: `403 revoked`.
   **Delete key**, **Register** again. Forget (`/poc/forget`) → `403 unknown`.
5. **Register (2 min)**, wait 2 minutes → **Check state** fails in the handshake (what Android reports).
6. Server certificate checks, one server start each:
   `-leaf-start 720h` ("not before" 30 days ahead) → **accepted**;
   `-leaf-start -2h -leaf-validity 1h` (expired) → rejected;
   `-chain four` → rejected; `-chain tv-intermediate` → rejected.
7. TV clock set to 2020, then 2035 (TV settings) → still connects.
8. Clear the app's data (TV settings → Apps) → the key is gone (Diagnostics: "TV key: none").
9. Stream left on for 24 h → **Send report**.
