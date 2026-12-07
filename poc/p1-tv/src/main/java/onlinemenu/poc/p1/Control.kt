package onlinemenu.poc.p1

import android.content.Context
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.provider.Settings
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import org.json.JSONObject
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

/**
 * PoC tooling, not part of the design under test: a second SSE stream, without a client certificate, so
 * it also works before registration and after revocation. The PoC server runs the app's actions through
 * it ("command" events, answered at /poc/result) and announces new builds ("update" events). The app
 * also checks for a new build each time this stream opens: push, then pull, no polling (SPEC §1.4).
 * Always on while the app runs; reconnects with [retryDelay]. An outage is logged once, and again when
 * it ends. State is touched on the main thread only.
 */
class Control(private val context: Context, private val log: (String) -> Unit, private val run: (String) -> String) {
    private val main = Handler(Looper.getMainLooper())
    private val androidId = Settings.Secure.getString(context.contentResolver, Settings.Secure.ANDROID_ID).orEmpty()
    private var source: EventSource? = null
    private var running = false
    private var open = false
    private var everOpen = false
    private var attempt = 0
    private val retryToken = Any()
    private var retryPending = false
    private var downSince = 0L // when the stream was lost or first failed; 0 = open, or not tried yet

    private fun now() = SystemClock.elapsedRealtime()

    fun start() {
        if (running) return
        running = true
        attempt = 0
        connect()
    }

    fun stop() {
        running = false
        main.removeCallbacksAndMessages(null)
        source?.cancel()
        source = null
        open = false
    }

    fun summary() = "control ${if (open) "OPEN" else if (running) "reconnecting" else "stopped"} (Android ID $androidId)"

    private fun connect() {
        val url = BuildConfig.SERVER_URL.toHttpUrl().newBuilder().addPathSegments("poc/control")
            .addQueryParameter("id", androidId)
            .addQueryParameter("model", "${Build.MANUFACTURER} ${Build.MODEL}")
            .addQueryParameter("version", BuildConfig.VERSION_CODE.toString())
            .addQueryParameter("code", if (TvKeys.issuedCertificate() != null) TvKeys.code() else "")
            .build()
        val client = Net.plain.newBuilder().readTimeout(75, TimeUnit.SECONDS).build()
        source = EventSources.createFactory(client).newEventSource(Request.Builder().url(url).build(), object : EventSourceListener() {
            override fun onOpen(eventSource: EventSource, response: Response) {
                main.post {
                    if (eventSource !== source) return@post
                    when {
                        downSince != 0L && everOpen -> log("Control stream back after %.1f s, %d attempt(s)".format((now() - downSince) / 1000.0, attempt))
                        downSince != 0L -> log("Control stream open after %d attempt(s): the PoC server can run commands".format(attempt))
                        else -> log("Control stream open: the PoC server can run commands (Android ID $androidId)")
                    }
                    open = true
                    everOpen = true
                    attempt = 0
                    downSince = 0
                    Update.check(context)
                }
            }

            override fun onEvent(eventSource: EventSource, id: String?, type: String?, data: String) {
                main.post {
                    if (eventSource !== source) return@post
                    when (type) {
                        "command" -> runCommand(JSONObject(data))
                        "update" -> Update.check(context)
                    }
                }
            }

            override fun onClosed(eventSource: EventSource) {
                main.post { if (eventSource === source) dropped("closed by the server") }
            }

            override fun onFailure(eventSource: EventSource, t: Throwable?, response: Response?) {
                val why = response?.takeUnless { it.isSuccessful }?.let { "HTTP ${it.code}" } ?: t?.let(::describe) ?: "connection ended"
                main.post { if (eventSource === source) dropped(why) }
            }
        })
    }

    private fun dropped(why: String) {
        open = false
        if (downSince == 0L) {
            downSince = now()
            log("Control stream ${if (everOpen) "lost" else "not available"} ($why); reconnecting by itself, not logged again until it's back")
        }
        if (!running) return
        schedule(retryDelay(attempt++))
    }

    private fun schedule(delay: Long) {
        main.removeCallbacksAndMessages(retryToken)
        retryPending = true
        main.postAtTime({ retryPending = false; if (running) connect() }, retryToken, SystemClock.uptimeMillis() + delay)
    }

    /** Main thread: the TV's network came back. A waiting retry is replaced by one within the window. */
    fun networkBack() {
        if (!running || !retryPending) return
        attempt = 0
        schedule(networkBackDelay())
    }

    /** Runs a command off the main thread and sends its result back; a lost answer is retried a few times. */
    private fun runCommand(cmd: JSONObject) {
        val id = cmd.optString("id")
        val name = cmd.optString("do")
        thread(name = "command") {
            val result = runCatching { run(name) }.getOrElse { "$name failed: ${describe(it)}" }
            log("Remote command $name → $result")
            val url = BuildConfig.SERVER_URL.toHttpUrl().newBuilder().addPathSegments("poc/result")
                .addQueryParameter("cmd", id).addQueryParameter("tv", androidId).build()
            repeat(4) { attempt ->
                val sent = runCatching {
                    val request = Request.Builder().url(url).post(result.toRequestBody("text/plain; charset=utf-8".toMediaType())).build()
                    Net.plain.newCall(request).execute().use { it.isSuccessful }
                }.getOrDefault(false)
                if (sent) return@thread
                Thread.sleep(retryDelay(attempt))
            }
            log("Remote command $name: the result couldn't be sent back (it is in this log)")
        }
    }
}
