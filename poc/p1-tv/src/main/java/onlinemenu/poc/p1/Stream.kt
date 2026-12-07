package onlinemenu.poc.p1

import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import okhttp3.Request
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import org.json.JSONObject
import java.util.concurrent.TimeUnit
import kotlin.random.Random

/**
 * Every retry in the app (SPEC §10.5): about 1, 2, 5, 10 s, then every 30–60 s, plus up to 50 % random
 * jitter, so a restarting server isn't hit by all TVs at once.
 */
fun retryDelay(attempt: Int): Long {
    val base = listOf(1, 2, 5, 10).getOrElse(attempt) { 30 + Random.nextInt(31) } * 1000L
    return base + Random.nextLong(base / 2 + 1)
}

/**
 * When the TV's network comes back, a connection that is waiting to retry doesn't wait out its backoff: it
 * reconnects after a random delay within this window (agreed 2026-12-07). A setting of its own, so a
 * longer backoff later doesn't slow the return after a router reboot; the window still spreads the TVs of
 * all stores, whose routers reboot at about the same time.
 */
const val NETWORK_BACK_WINDOW_MS = 10_000L

fun networkBackDelay(): Long = Random.nextLong(NETWORK_BACK_WINDOW_MS + 1)

/**
 * The main SSE stream (SPEC §10.2, §10.5): heartbeats carry the server time; no data for 75 s
 * (2.5 heartbeats) = dead connection; reconnect with [retryDelay]. A "revoked" event or answer stops it
 * for good; so does "unknown". All state is touched on the main thread only.
 */
class Stream(private val log: (String) -> Unit, private val changed: () -> Unit) {
    private val main = Handler(Looper.getMainLooper())
    private var source: EventSource? = null
    private var attempt = 0
    private val retryToken = Any()
    private var retryPending = false

    var running = false
        private set
    private var startedAt = 0L
    private var openedAt = 0L // when the current connection opened; 0 = not connected
    private var droppedAt = 0L // when the last connection ended while running; 0 = none since it opened
    private var connectedTotal = 0L
    private var heartbeats = 0
    private var failures = 0
    private var lastHeartbeat = 0L

    private fun now() = SystemClock.elapsedRealtime()

    fun start() {
        if (running) return
        running = true
        attempt = 0
        startedAt = now()
        connectedTotal = 0
        heartbeats = 0
        failures = 0
        connect()
    }

    fun stop() {
        running = false
        droppedAt = 0
        main.removeCallbacksAndMessages(null)
        source?.cancel()
        source = null
        markClosed()
    }

    private fun connect() {
        val client = Net.client().newBuilder().readTimeout(75, TimeUnit.SECONDS).build()
        val request = Request.Builder().url("${BuildConfig.SERVER_URL}/v1/events").build()
        source = EventSources.createFactory(client).newEventSource(request, object : EventSourceListener() {
            override fun onOpen(eventSource: EventSource, response: Response) {
                main.post {
                    if (eventSource !== source) return@post
                    val back = if (droppedAt != 0L) " after %.1f s without a stream, %d attempt(s)".format((now() - droppedAt) / 1000.0, attempt) else ""
                    attempt = 0
                    droppedAt = 0
                    openedAt = now()
                    log("Stream open (${response.protocol})$back")
                    changed()
                }
            }

            override fun onEvent(eventSource: EventSource, id: String?, type: String?, data: String) {
                main.post {
                    if (eventSource !== source) return@post
                    runCatching { JSONObject(data).getString("serverTime") }.getOrNull()?.let(Net.store::updateServerTime)
                    when (type) {
                        "heartbeat" -> {
                            heartbeats++
                            lastHeartbeat = now()
                        }
                        "revoked" -> {
                            log("REVOKED event: stopping, no reconnect (SPEC §9.12)")
                            stop()
                        }
                        else -> log("Event $type: $data")
                    }
                    changed()
                }
            }

            override fun onClosed(eventSource: EventSource) {
                main.post {
                    if (eventSource !== source) return@post
                    markClosed()
                    log("Stream closed by the server")
                    retry()
                }
            }

            override fun onFailure(eventSource: EventSource, t: Throwable?, response: Response?) {
                // A response that was accepted (200) and then broke off is a dropped connection, not a refusal.
                val answer = response?.takeUnless { it.isSuccessful }?.let { r -> "HTTP ${r.code} ${runCatching { r.body?.string() }.getOrNull().orEmpty().trim()}" }
                main.post {
                    if (eventSource !== source) return@post
                    markClosed()
                    failures++
                    if (response?.code == 403) {
                        log("Stream refused: $answer: stopping, no reconnect")
                        stop()
                    } else {
                        log(if (answer != null || response == null) "Stream failed: ${answer ?: describe(t)}" else "Stream dropped: ${t?.let(::describe) ?: "connection ended"}")
                        askTime()
                        retry()
                    }
                }
            }
        })
    }

    private fun retry() {
        if (!running) return
        val delay = retryDelay(attempt)
        attempt++
        log("Reconnecting in %.1f s".format(delay / 1000.0))
        schedule(delay)
    }

    private fun schedule(delay: Long) {
        main.removeCallbacksAndMessages(retryToken)
        retryPending = true
        main.postAtTime({ retryPending = false; if (running) connect() }, retryToken, SystemClock.uptimeMillis() + delay)
    }

    /** Main thread: the TV's network came back. A waiting retry is replaced by one within the window. */
    fun networkBack() {
        if (!running || !retryPending) return
        val delay = networkBackDelay()
        attempt = 0
        log("Stream: network back, reconnecting in %.1f s instead of waiting out the backoff".format(delay / 1000.0))
        schedule(delay)
    }

    /** When the main connection fails, the TV asks the time endpoint (SPEC §9.4). */
    private fun askTime() {
        Thread {
            val result = runCatching {
                Net.plain.newCall(Request.Builder().url("${BuildConfig.SERVER_URL}/v1/time").build()).execute()
                    .use { "HTTP ${it.code}" }
            }.getOrElse { describe(it) }
            main.post { log("Time endpoint: $result") }
        }.start()
    }

    private fun markClosed() {
        if (openedAt != 0L) {
            connectedTotal += now() - openedAt
            openedAt = 0
            if (running) droppedAt = now()
        }
        changed()
    }

    fun summary(): String {
        if (startedAt == 0L) return "stream not started"
        val total = now() - startedAt
        val connected = connectedTotal + if (openedAt != 0L) now() - openedAt else 0
        val pct = if (total > 0) 100.0 * connected / total else 0.0
        val since = if (lastHeartbeat == 0L) "none yet" else "${(now() - lastHeartbeat) / 1000} s ago"
        return "stream ${if (openedAt != 0L) "OPEN" else if (running) "reconnecting" else "stopped"}; " +
            "connected %.2f %% of %s; heartbeats %d (last %s); failures %d".format(pct, hms(total), heartbeats, since, failures)
    }

    private fun hms(ms: Long): String {
        val s = ms / 1000
        return "%d:%02d:%02d".format(s / 3600, s / 60 % 60, s % 60)
    }
}
