package onlinemenu.poc.p1

import android.app.Activity
import android.content.Intent
import android.graphics.Typeface
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.util.Base64
import android.util.Log
import android.view.View
import android.view.WindowManager
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import java.io.File
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.util.Date
import java.util.concurrent.FutureTask
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread

/**
 * P1.2 proof of concept: one screen with buttons for each test and a log. The actions that need nobody
 * looking at the screen can also be run by the PoC server, through the control stream ([Control]);
 * results reach the server as reports ("report"), because there is no adb.
 */
private var crashHandlerInstalled = false

class MainActivity : Activity() {
    companion object {
        const val STARTED_BY = "startedBy"
    }

    private val main = Handler(Looper.getMainLooper())
    private val logText = StringBuilder()
    private lateinit var status: TextView
    private lateinit var logView: TextView
    private lateinit var scroll: ScrollView
    private lateinit var stream: Stream
    private lateinit var netWatch: NetWatch
    private lateinit var control: Control

    /**
     * Every action that needs nobody looking at the screen, by name: run by the buttons and by the PoC
     * server (`/poc/command?do=<name>`). Each blocks until done and returns its result; any thread.
     */
    private val actions: Map<String, () -> String> = linkedMapOf(
        "diagnostics" to { diagnostics(this) },
        "register" to { register(null) },
        "register-2min" to { register(120) },
        "state" to { get("/v1/state", "State", withCertificate = true) },
        "time" to { get("/v1/time", "Time", withCertificate = false) },
        "delete-key" to ::deleteKey,
        "stream-on" to { onMain(::streamOn) },
        "stream-off" to { onMain(::streamOff) },
        "stream" to { onMain { stream.summary() } },
        "report" to ::sendReport,
        "update" to { Update.check(applicationContext); "Update check started; its result goes to the log" },
        "clear-log" to { onMain(::clearLog) },
    )

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        Net.store = Store(this)
        stream = Stream(::log) { updateStatus() }
        setContentView(buildUi())
        logText.append(AppLog.read(this).takeLast(150_000))
        logView.text = logText
        AppLog.sink = { line -> main.post { show(line) } }
        recordCrashes()
        log("=== App started (version ${BuildConfig.VERSION_CODE}, device clock ${Date()}) === server ${BuildConfig.SERVER_URL}")
        // Android hands a reopened task the intent that first created it, so the update receiver's mark
        // counts only within a minute of the update.
        val markedAt = intent.getLongExtra(STARTED_BY, 0L)
        val byUpdate = savedInstanceState == null && markedAt != 0L && SystemClock.elapsedRealtime() - markedAt < 60_000 &&
            intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY == 0
        log("Started by: ${if (byUpdate) "the update receiver (restart after update worked)" else "launcher, recents or another app"}")
        log(runCatching { exitReasons(this) }.getOrElse { "Exit reasons: ${describe(it)}" })
        log(diagnostics(this))
        netWatch = NetWatch(this, ::log).also { it.start() }
        control = Control(applicationContext, ::log, ::runAction).also { it.start() }
        if (Net.store.streamOn && TvKeys.issuedCertificate() != null) {
            log("Stream: starting by itself (the TV is registered)")
            stream.start()
        }
        tick()
    }

    private var pausedAt = 0L

    /** Logged so a report shows when something covered the app (a confirmation dialog, another app). */
    override fun onPause() {
        super.onPause()
        pausedAt = SystemClock.elapsedRealtime()
        log("Screen: the app is covered or left (onPause)")
    }

    override fun onResume() {
        super.onResume()
        if (pausedAt != 0L) log("Screen: the app is in front again after %.1f s".format((SystemClock.elapsedRealtime() - pausedAt) / 1000.0))
        pausedAt = 0L
    }

    override fun onDestroy() {
        AppLog.sink = null
        netWatch.stop()
        control.stop()
        stream.stop()
        main.removeCallbacksAndMessages(null)
        super.onDestroy()
    }

    private fun buildUi(): View {
        val pad = (12 * resources.displayMetrics.density).toInt()
        status = TextView(this).apply { textSize = 16f; setPadding(pad, pad, pad, pad / 2) }
        logView = TextView(this).apply { textSize = 12f; typeface = Typeface.MONOSPACE; setPadding(pad, 0, pad, pad) }
        scroll = ScrollView(this).apply { addView(logView) }

        val buttons: List<List<Pair<String, () -> Unit>>> = listOf(
            listOf(
                "Diagnostics" to { act("diagnostics") },
                "Register" to { act("register") },
                "Register (2 min)" to { act("register-2min") },
                "Check state" to { act("state") },
                "Time" to { act("time") },
                "Delete key" to { act("delete-key") },
                "Resolution test" to { startActivity(Intent(this, ResolutionActivity::class.java)) },
            ),
            listOf(
                "Stream on/off" to { log(if (stream.running) streamOff() else streamOn()) },
                "Overlay settings" to { log("Display over other apps: ${openSettings(this, ACTION_OVERLAY)}") },
                "Install settings" to { log("Install unknown apps: ${openSettings(this, ACTION_INSTALL)}") },
                "Send report" to { act("report") },
                "Clear log" to { clearLog() },
            ),
        )
        val root = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        root.addView(status)
        for (row in buttons) {
            val line = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL; setPadding(pad, 0, pad, 0) }
            for ((label, action) in row) {
                line.addView(
                    Button(this).apply { text = label; isAllCaps = false; setOnClickListener { action() } },
                    LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f),
                )
            }
            root.addView(line)
        }
        root.addView(scroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))
        return root
    }

    // --- Crashes: without adb, the app keeps its own crash record --------------------------------

    /** Shows the previous crash, if any, and saves the next one (with the end of the log) to a file. */
    private fun recordCrashes() {
        val file = File(filesDir, "crash.txt")
        if (file.exists()) {
            log("=== PREVIOUS CRASH ===\n" + file.readText() + "=== end of crash ===")
            file.delete()
        }
        if (crashHandlerInstalled) return
        crashHandlerInstalled = true
        val previous = Thread.getDefaultUncaughtExceptionHandler()
        Thread.setDefaultUncaughtExceptionHandler { thread, e ->
            runCatching {
                file.writeText(
                    "${Date()} on thread ${thread.name}\n${Log.getStackTraceString(e)}\n",
                )
            }
            previous?.uncaughtException(thread, e)
        }
    }

    // --- Log and status ---------------------------------------------------------------------------

    /** Any thread. */
    private fun log(message: String) = AppLog.write(applicationContext, message)

    /** Main thread: a line just written to the log. */
    private fun show(line: String) {
        logText.append(line)
        if (logText.length > 200_000) logText.delete(0, logText.length - 150_000)
        logView.text = logText
        scroll.post { scroll.scrollTo(0, logView.bottom) }
    }

    private fun updateStatus() {
        val key = when {
            TvKeys.issuedCertificate() != null -> "registered, code ${TvKeys.code()}"
            TvKeys.hasKey() -> "key only, code ${TvKeys.code()}"
            else -> "no key"
        }
        status.text = "Server time ${Date(Net.store.serverTime)} · TV: $key · ${control.summary()}\n${stream.summary()}"
    }

    private fun tick() {
        updateStatus()
        main.postDelayed(::tick, 1000)
    }

    // --- Actions -----------------------------------------------------------------------------------

    private fun runAction(name: String): String =
        actions[name]?.invoke() ?: "Unknown command \"$name\". Commands: ${actions.keys.joinToString()}"

    /** A button: runs the action off the main thread and logs its result. */
    private fun act(name: String) {
        thread { log(runAction(name)) }
    }

    /** Runs [block] on the main thread and waits for its result. */
    private fun <T> onMain(block: () -> T): T {
        if (Looper.myLooper() == Looper.getMainLooper()) return block()
        val task = FutureTask(block)
        main.post(task)
        return task.get(10, TimeUnit.SECONDS)
    }

    /** Main thread. */
    private fun streamOn(): String {
        Net.store.streamOn = true
        stream.start()
        updateStatus()
        return "Stream switched on" + if (TvKeys.issuedCertificate() == null) " (no certificate yet: it fails until the TV is registered)" else ""
    }

    /** Main thread. */
    private fun streamOff(): String {
        Net.store.streamOn = false
        stream.stop()
        updateStatus()
        return "Stream switched off; it stays off, also after restarts, until switched on"
    }

    /** Main thread. */
    private fun clearLog(): String {
        logText.clear()
        logView.text = ""
        AppLog.clear(this)
        return "Log cleared"
    }

    /** Key (if none yet) → certificate request → registration → certificate stored with the key. */
    private fun register(validitySeconds: Int?): String {
        val lines = mutableListOf<String>()
        try {
            if (TvKeys.hasKey() && !TvKeys.allowsTlsSigning()) {
                TvKeys.delete()
                Net.reset()
                lines += "Old key without DIGEST_NONE deleted; making a new one"
            }
            if (!TvKeys.hasKey()) {
                val t0 = SystemClock.elapsedRealtime()
                TvKeys.generate()
                lines += "Key generated in ${SystemClock.elapsedRealtime() - t0} ms, ${TvKeys.securityLevel()}"
            }
            val body = JSONObject()
                .put("csr", Base64.encodeToString(TvKeys.certificateRequest(), Base64.NO_WRAP))
                .apply { if (validitySeconds != null) put("validitySeconds", validitySeconds) }
                .toString()
            val request = Request.Builder().url("${BuildConfig.SERVER_URL}/v1/register")
                .post(body.toRequestBody("application/json".toMediaType())).build()
            Net.plain.newCall(request).execute().use { response ->
                val text = response.body?.string().orEmpty()
                if (!response.isSuccessful) {
                    lines += "Register: HTTP ${response.code} $text"
                    return lines.joinToString("\n")
                }
                val json = JSONObject(text)
                val der = Base64.decode(json.getString("certificate"), Base64.DEFAULT)
                val cert = CertificateFactory.getInstance("X.509").generateCertificate(der.inputStream()) as X509Certificate
                TvKeys.storeCertificate(cert)
                Net.reset()
                val serverCode = json.getString("code")
                lines += "Registered: server code $serverCode, TV code ${TvKeys.code()} " +
                    "(${if (serverCode == TvKeys.code()) "match" else "MISMATCH"}); expires ${cert.notAfter}; " +
                    "stored with the key: ${TvKeys.issuedCertificate() != null}"
            }
            onMain {
                if (Net.store.streamOn && !stream.running) {
                    stream.start()
                    lines += "Stream started by itself"
                }
            }
        } catch (e: Exception) {
            lines += "Register failed: ${describe(e)}"
        }
        return lines.joinToString("\n")
    }

    private fun get(path: String, label: String, withCertificate: Boolean): String {
        val result = runCatching {
            (if (withCertificate) Net.client() else Net.plain).newCall(Request.Builder().url("${BuildConfig.SERVER_URL}$path").build()).execute()
                .use { "HTTP ${it.code} ${it.body?.string().orEmpty().trim()}" }
        }.getOrElse { describe(it) }
        return "$label: $result"
    }

    private fun deleteKey(): String {
        onMain { stream.stop() }
        TvKeys.delete()
        Net.reset()
        return "Key and certificate deleted; stream stopped"
    }

    private fun sendReport(): String {
        val report = diagnostics(this) + "\n=== Stream ===\n" + onMain { stream.summary() } + "\n\n=== Log ===\n" + AppLog.read(this)
        val result = runCatching {
            val request = Request.Builder().url("${BuildConfig.SERVER_URL}/poc/report")
                .post(report.toRequestBody("text/plain; charset=utf-8".toMediaType())).build()
            Net.plain.newCall(request).execute().use { "HTTP ${it.code} ${it.body?.string().orEmpty().trim()}" }
        }.getOrElse { describe(it) }
        return "Report sent: $result"
    }
}
