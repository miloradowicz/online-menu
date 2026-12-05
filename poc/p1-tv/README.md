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
| Update app | Asks `/poc/apk/version`; if the server's build is newer, downloads `/poc/apk`, checks its SHA-256 and installs it through PackageInstaller. The first update after a USB install asks for confirmation, later ones are silent; the app restarts itself |
| Resolution test | PoC P5: a full-screen test pattern in a normal view (mode 1), then on a SurfaceView with a buffer of the panel's size behind the window (2) and on top of it (2b), then encoded on the TV as H.264 and decoded onto a SurfaceView, the video layer (3). OK or ► next mode, ◄ previous, Back leaves |
| Clear log | Empties the log |

The log is kept in a file, so it survives the app being closed, killed or updated. It also records why the
previous process ended (crash, killed by the system, update), any crash's stack trace, every change of the
TV's network (down, back with its address, gateway and whether internet was confirmed), and each stream
reconnect with how long the TV was without a stream.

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
8. Clear the app's data (TV settings → Apps) → the key is gone (Diagnostics: "TV key: none"). The sample
   has no "clear data": uninstall and reinstall instead.
9. Stream left on for 24 h, through the network's nightly reboot (04:00) → **Send report**. The stream must
   be back within minutes of the network.

## Resolution test (P5)
First look in the TV's display settings for a "UI resolution" or "screen resolution" option, separate
from the output mode, and note it. Then **Resolution test**, in each mode from about 1 m and close up:
- **1-px lines and checkerboard**: even and crisp = full resolution; uneven stripes (every other line
  thicker) = scaled up from 720p; grey or moiré = drawn at full size but scaled down and up again.
- **Menu text**: the smallest line still readable.
- **Thin circles**: smooth, or with moiré patterns.
- **The frame at the edge**: all four sides visible, or the image is cropped.

Mode 1 is the baseline (720p on the sample). P5 passes if a mode looks clearly sharper than mode 1. On
the sample, modes 2 and 2b looked worse (2026-12-05).

Mode 3 encodes the pattern once when first opened (a few seconds; a note shows progress), then shows the
decoded frame; the log records the encoder, decoder and frame size. H.264 compression may soften the
1-px checkerboard slightly even at full resolution: judge mainly the lines and the text.

Mode 3 has two pictures, A and B (a large letter shows which). **▲** swaps on the same decoder (the old
picture should stay up until the new one is decoded), **▼** swaps on a new decoder; watch for a black
flash and note how quick each is (the log has the times). Both pictures are saved to files once encoded,
and the test screen reopens in the mode last shown. To test a restart: in mode 3 press Home (the
firmware closes the app), open the app again → Resolution test: mode 3 should come back within about a
second, loaded from the files. Also turn the TV off (standby) and on while mode 3 is showing.
