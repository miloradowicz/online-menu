package onlinemenu.poc.p1

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.Service
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.ServiceInfo
import android.graphics.PixelFormat
import android.hardware.display.DisplayManager
import android.os.Build
import android.os.Handler
import android.os.IBinder
import android.os.Looper
import android.os.PowerManager
import android.os.SystemClock
import android.provider.Settings
import android.util.Base64
import android.view.Display
import android.view.View
import android.view.WindowManager
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import org.json.JSONObject
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.util.concurrent.FutureTask
import java.util.concurrent.TimeUnit

/**
 * PoC P2: the app's runtime model (SPEC §11.1, §11.3, §11.11). A foreground service of type "special use"
 * holds the connection (main stream, control stream, network log) whether or not the menu is on screen,
 * and brings the menu back:
 *  - on boot, after an update and after a crash (it is started for that);
 *  - when the screen turns on (wake from standby);
 *  - when the menu has been hidden for 15 minutes (paused while the screen is off).
 * Every attempt is checked: if the menu isn't in front 5 s later, that is logged (with "Display over other
 * apps", it is tried once more with a brief overlay window: the Android 15 workaround, R3). It also logs
 * the screen signals, the screensaver, the display's state and how long the CPU slept, so a report shows
 * what standby is on each model. All state is touched on the main thread only.
 */
class MenuService : Service() {
    companion object {
        const val REASON = "reason"
        const val BY_BOOT = "boot"
        const val BY_UPDATE = "update"
        const val BY_CRASH = "crash restart"
        const val BY_APP = "app start"

        @Volatile
        var instance: MenuService? = null
            private set

        /** Starts the service (or delivers [reason] to it); falls back to the screen if Android refuses. */
        fun start(context: Context, reason: String) {
            val intent = Intent(context, MenuService::class.java).putExtra(REASON, reason)
            try {
                context.startForegroundService(intent)
            } catch (e: Exception) {
                AppLog.write(context, "Service could not be started ($reason): ${describe(e)}; starting the screen instead")
                runCatching {
                    context.startActivity(Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK).putExtra(MainActivity.REASON, reason))
                }.onFailure { AppLog.write(context, "Screen could not be started either: ${describe(it)}") }
            }
        }
    }

    private val main = Handler(Looper.getMainLooper())
    private lateinit var stream: Stream
    private lateinit var control: Control
    private lateinit var netWatch: NetWatch
    private lateinit var power: PowerManager
    private lateinit var displays: DisplayManager

    private val createdAt = SystemClock.elapsedRealtime()
    private var foreground = "not yet"
    private var screenOn = true
    private var screenOffAt = 0L
    private var sleptBeforeOff = 0L // CPU sleep (elapsedRealtime - uptimeMillis) when the screen went off
    private var displayState = -1
    private var state = "" // "visible", "hidden" or "screen off" (SPEC §11.11)
    private var stateSince = 0L
    private var timerDue = 0L // elapsedRealtime when the return timer fires; 0 = not running
    private var timerLeft = 0L // what was left when the timer was paused by the screen going off
    private var timerFor = 0 // minutes the running timer was set for

    private fun now() = SystemClock.elapsedRealtime()
    private fun slept() = SystemClock.elapsedRealtime() - SystemClock.uptimeMillis()
    private fun log(message: String) = AppLog.write(applicationContext, message)

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        instance = this
        goForeground()
        power = getSystemService(PowerManager::class.java)
        displays = getSystemService(DisplayManager::class.java)
        log("Service created (foreground: $foreground)")
        // Off the main thread: the diagnostics (a test Keystore key: 3.7 s on the sample) and the HTTP clients'
        // set-up (1.6 s) blocked it while the menu was coming up (seen by MainWatch, 2026-12-07).
        kotlin.concurrent.thread(name = "diagnostics") { log(diagnostics(this)) }
        stream = Stream(::log) {}
        netWatch = NetWatch(this, ::log) { main.post { stream.networkBack(); control.networkBack() } }.also { it.start() }
        control = Control(applicationContext, ::log, ::runAction)
        kotlin.concurrent.thread(name = "net-init") {
            runCatching {
                Net.plain
                if (TvKeys.issuedCertificate() != null) Net.client()
            }.onFailure { log("HTTP client set-up failed: ${describe(it)}") }
            main.post {
                control.start()
                if (Net.store.streamOn && TvKeys.issuedCertificate() != null) {
                    log("Stream: starting by itself (the TV is registered)")
                    stream.start()
                }
            }
        }
        screenOn = power.isInteractive
        displayState = displays.getDisplay(Display.DEFAULT_DISPLAY)?.state ?: -1
        val filter = IntentFilter().apply {
            addAction(Intent.ACTION_SCREEN_ON)
            addAction(Intent.ACTION_SCREEN_OFF)
            addAction(Intent.ACTION_DREAMING_STARTED)
            addAction(Intent.ACTION_DREAMING_STOPPED)
        }
        if (Build.VERSION.SDK_INT >= 33) registerReceiver(screenReceiver, filter, RECEIVER_NOT_EXPORTED) else registerReceiver(screenReceiver, filter)
        displays.registerDisplayListener(displayListener, main)
        Visibility.listener = ::update
        update()
        main.postDelayed(::alive, 10 * 60_000L)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        goForeground() // required after every startForegroundService
        val reason = intent?.getStringExtra(REASON)
        log("Service started by: ${reason ?: "Android (restarted after the process ended)"}")
        if (reason == BY_BOOT || reason == BY_UPDATE || reason == BY_CRASH) bringToFront(reason)
        return START_STICKY
    }

    override fun onDestroy() {
        log("Service destroyed")
        Visibility.listener = null
        runCatching { unregisterReceiver(screenReceiver) }
        displays.unregisterDisplayListener(displayListener)
        netWatch.stop()
        control.stop()
        stream.stop()
        main.removeCallbacksAndMessages(null)
        instance = null
        super.onDestroy()
    }

    /** Foreground with type "special use" (SPEC §11.1); the notification isn't shown on TVs. */
    private fun goForeground() {
        val nm = getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel("service", "Menu connection", NotificationManager.IMPORTANCE_LOW))
        val n = Notification.Builder(this, "service")
            .setSmallIcon(android.R.drawable.ic_menu_view)
            .setContentTitle("Online Menu")
            .setContentText("Keeps the menu connected")
            .setOngoing(true)
            .build()
        foreground = try {
            if (Build.VERSION.SDK_INT >= 34) {
                startForeground(1, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
                "yes, type special use"
            } else {
                startForeground(1, n)
                "yes (no type needed before Android 14)"
            }
        } catch (e: Exception) {
            "FAILED: ${describe(e)}".also { log("Service could not go to the foreground: ${describe(e)}") }
        }
    }

    // --- Screen state (SPEC §11.11) and the return timer (§11.3) -------------------------------------

    private val screenReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            when (intent.action) {
                Intent.ACTION_SCREEN_OFF -> {
                    screenOn = false
                    screenOffAt = now()
                    sleptBeforeOff = slept()
                    log("Screen OFF (interactive ${power.isInteractive})")
                    update()
                }
                Intent.ACTION_SCREEN_ON -> {
                    screenOn = true
                    Timing.mark("screen on")
                    val off = if (screenOffAt != 0L) " after ${hms(now() - screenOffAt)} off, the CPU asleep for ${hms(slept() - sleptBeforeOff)} of it" else ""
                    log("Screen ON$off (interactive ${power.isInteractive})")
                    update()
                    if (state == "hidden") bringToFront("screen on") else log("Screen on: the menu is already in front")
                }
                Intent.ACTION_DREAMING_STARTED -> log("Screensaver started")
                Intent.ACTION_DREAMING_STOPPED -> log("Screensaver stopped")
            }
        }
    }

    /** A second source for the screen: the display's own state (on, off, doze), logged when it changes. */
    private val displayListener = object : DisplayManager.DisplayListener {
        override fun onDisplayChanged(displayId: Int) {
            if (displayId != Display.DEFAULT_DISPLAY) return
            val s = displays.getDisplay(displayId)?.state ?: return
            if (s == displayState) return
            displayState = s
            log("Display state: ${displayStateName(s)}")
        }

        private fun displayStateName(s: Int) = when (s) {
            Display.STATE_OFF -> "OFF"
            Display.STATE_ON -> "ON"
            Display.STATE_DOZE -> "DOZE"
            Display.STATE_DOZE_SUSPEND -> "DOZE_SUSPEND"
            Display.STATE_ON_SUSPEND -> "ON_SUSPEND"
            Display.STATE_VR -> "VR"
            else -> "UNKNOWN ($s)"
        }

        override fun onDisplayAdded(displayId: Int) {}
        override fun onDisplayRemoved(displayId: Int) {}
    }

    private fun update() {
        val s = when {
            !screenOn -> "screen off"
            Visibility.started == 0 -> "hidden"
            else -> "visible"
        }
        if (s == state) return
        val was = if (state.isEmpty()) "" else " (was $state for ${hms(now() - stateSince)})"
        state = s
        stateSince = now()
        log("Menu state: $s$was")
        when (s) {
            "hidden" -> startTimer()
            "screen off" -> pauseTimer()
            "visible" -> cancelTimer()
        }
    }

    private val timerFired = Runnable {
        timerDue = 0
        timerLeft = 0
        bringToFront("$timerFor-minute timer")
    }

    private fun startTimer() {
        val minutes = Net.store.returnMinutes
        if (minutes <= 0) {
            log("Return timer: off (test setting), the menu stays hidden")
            return
        }
        val ms = if (timerLeft > 0) timerLeft else minutes * 60_000L
        timerLeft = 0
        timerFor = minutes
        timerDue = now() + ms
        main.removeCallbacks(timerFired)
        main.postDelayed(timerFired, ms)
        log("Return timer: the menu comes back in ${hms(ms)}")
    }

    private fun pauseTimer() {
        if (timerDue == 0L) return
        main.removeCallbacks(timerFired)
        timerLeft = maxOf(1000L, timerDue - now())
        timerDue = 0
        log("Return timer paused (screen off), ${hms(timerLeft)} left")
    }

    private fun cancelTimer() {
        if (timerDue != 0L || timerLeft != 0L) log("Return timer cancelled (the menu is back)")
        main.removeCallbacks(timerFired)
        timerDue = 0
        timerLeft = 0
    }

    // --- Bringing the menu to the front (SPEC §11.3) --------------------------------------------------

    private fun bringToFront(reason: String) {
        if (Visibility.started > 0) {
            log("Bring the menu to the front ($reason): it is already in front")
            return
        }
        val at = now()
        Timing.mark("the request ($reason)")
        log("Bringing the menu to the front ($reason); Display over other apps granted: ${Settings.canDrawOverlays(this)}")
        launch(reason, overlay = false)
        main.postDelayed({ checkFront(reason, at, retried = false) }, 5000)
    }

    private fun launch(reason: String, overlay: Boolean) {
        val window = if (overlay) {
            runCatching { addOverlayWindow() }.onFailure { log("Overlay window failed: ${describe(it)}") }.getOrNull()
        } else {
            null
        }
        runCatching {
            startActivity(Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK).putExtra(MainActivity.REASON, reason))
        }.onFailure { log("Starting the screen failed ($reason): ${describe(it)}") }
        if (window != null) main.postDelayed({ runCatching { getSystemService(WindowManager::class.java).removeView(window) } }, 3000)
    }

    /** A 1-pixel invisible overlay window: on Android 15 an app may need a visible one to start a screen. */
    private fun addOverlayWindow(): View {
        val view = View(this)
        val params = WindowManager.LayoutParams(
            1, 1, WindowManager.LayoutParams.TYPE_APPLICATION_OVERLAY,
            WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE or WindowManager.LayoutParams.FLAG_NOT_TOUCHABLE,
            PixelFormat.TRANSLUCENT,
        )
        getSystemService(WindowManager::class.java).addView(view, params)
        return view
    }

    private fun checkFront(reason: String, at: Long, retried: Boolean) {
        if (Visibility.started > 0) return // the screen logged how long it took
        if (!retried && Settings.canDrawOverlays(this)) {
            log("The menu is not in front 5 s after the request ($reason): trying again with a brief overlay window (Android 15 workaround, R3)")
            Timing.mark("the request ($reason, with an overlay window)")
            launch(reason, overlay = true)
            main.postDelayed({ checkFront(reason, at, retried = true) }, 5000)
            return
        }
        log("Menu NOT brought to the front ($reason): still not in front ${(now() - at) / 1000} s after the request " +
            "(Display over other apps granted: ${Settings.canDrawOverlays(this)})")
        if (state == "hidden") startTimer()
    }

    // --- Status -------------------------------------------------------------------------------------------

    private fun timerText(): String = when {
        Net.store.returnMinutes <= 0 -> "off (test setting)"
        timerDue != 0L -> "${hms(timerDue - now())} left"
        timerLeft != 0L -> "paused, ${hms(timerLeft)} left"
        else -> "${Net.store.returnMinutes} min, not running"
    }

    /** Main thread. */
    fun summary(): String =
        "menu $state for ${hms(now() - stateSince)}; return timer ${timerText()}; " +
            "device up ${hms(now())}, CPU asleep ${hms(slept())} of it; service up ${hms(now() - createdAt)} (foreground: $foreground); " +
            "Display over other apps ${Settings.canDrawOverlays(this)}; Install unknown apps ${packageManager.canRequestPackageInstalls()}\n" +
            "display path: ${MenuLayer.path}; main thread: ${MainWatch.summary()}; ${Launcher.summary(this)}\n" +
            "${control.summary()}\n${stream.summary()}"

    /** Every 10 minutes: shows in the log whether the process ran (and the CPU slept) during standby. */
    private fun alive() {
        log("Alive: menu $state, CPU asleep ${hms(slept())} since boot; ${stream.summary()}")
        main.postDelayed(::alive, 10 * 60_000L)
    }

    // --- Actions --------------------------------------------------------------------------------------------

    /**
     * Every action that needs nobody looking at the screen, by name: run by the buttons and by the PoC
     * server (`/poc/command?do=<name>`). Each blocks until done and returns its result; any thread.
     */
    private val actions: Map<String, () -> String> = linkedMapOf(
        "status" to { onMain(::summary) },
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
        "clear-log" to { AppLog.clear(this); "Log cleared" },
        "menu" to { menuToFront() },
        "home" to { leaveMenu(homeIntent(), "the home screen") },
        "open-app" to { otherApp().let { (intent, name) -> leaveMenu(intent, name) } },
        "timer-off" to { setTimer(0) },
        "timer-1min" to { setTimer(1) },
        "timer-15min" to { setTimer(15) },
        "encoder-sizes" to { VideoFrame.sizeTest(this) },
        "launcher-on" to { Launcher.set(this, true) },
        "launcher-off" to { Launcher.set(this, false) },
        "launcher" to { Launcher.summary(this) },
        "tv-launcher" to { Launcher.tvLauncherIntent(this)?.let { leaveMenu(it, "the TV's own launcher") } ?: "No other home app found" },
        "crash" to {
            main.postDelayed({ throw RuntimeException("Crash test (remote command)") }, 500)
            "Crashing in 0.5 s; the app should restart by itself and bring the menu up"
        },
    )

    fun runAction(name: String): String =
        actions[name]?.invoke() ?: "Unknown command \"$name\". Commands: ${actions.keys.joinToString()}"

    /** Runs [block] on the main thread and waits for its result. */
    private fun <T> onMain(block: () -> T): T {
        if (Looper.myLooper() == Looper.getMainLooper()) return block()
        val task = FutureTask(block)
        main.post(task)
        return task.get(10, TimeUnit.SECONDS)
    }

    /**
     * Waits up to [ms] for [done]; for the test commands only. Not on the main thread. [done] runs on this
     * thread, so a busy main thread doesn't delay the measurement.
     */
    private fun waitFor(ms: Long, done: () -> Boolean): Long? {
        val t0 = now()
        while (now() - t0 < ms) {
            if (done()) return now() - t0
            Thread.sleep(100)
        }
        return null
    }

    private fun menuToFront(): String {
        onMain { bringToFront("remote command") }
        val ms = waitFor(12_000) { Visibility.started > 0 }
        return if (ms != null) "Menu in front after $ms ms; ${onMain(::summary)}" else "Menu NOT in front 12 s after the request; ${onMain(::summary)}"
    }

    /** Opens another screen from ours (allowed while ours is in front), so the menu becomes hidden. */
    private fun leaveMenu(intent: Intent, name: String): String {
        if (Visibility.started == 0) return "The menu isn't in front, so the app can't open $name; ${onMain(::summary)}"
        onMain { startActivity(intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) }
        val ms = waitFor(5_000) { Visibility.started == 0 }
        return (if (ms != null) "Opened $name; the menu was hidden after $ms ms" else "Opened $name, but the menu is still in front after 5 s") +
            "; ${onMain(::summary)}"
    }

    private fun homeIntent() = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME)

    /** Another app for the "another app in front" checks: YouTube if installed, else the settings. */
    private fun otherApp(): Pair<Intent, String> {
        for (p in listOf("com.google.android.youtube.tv", "com.google.android.youtube.googletv", "com.google.android.youtube")) {
            val i = packageManager.getLeanbackLaunchIntentForPackage(p) ?: packageManager.getLaunchIntentForPackage(p)
            if (i != null) return i to p
        }
        return Intent(Settings.ACTION_SETTINGS) to "the settings (no YouTube found)"
    }

    private fun setTimer(minutes: Int): String = onMain {
        Net.store.returnMinutes = minutes
        if (state == "hidden") {
            cancelTimer()
            startTimer()
        }
        "Return timer set to ${if (minutes == 0) "off" else "$minutes min"} (kept across restarts); ${summary()}"
    }

    /** Main thread. */
    private fun streamOn(): String {
        Net.store.streamOn = true
        stream.start()
        return "Stream switched on" + if (TvKeys.issuedCertificate() == null) " (no certificate yet: it fails until the TV is registered)" else ""
    }

    /** Main thread. */
    private fun streamOff(): String {
        Net.store.streamOn = false
        stream.stop()
        return "Stream switched off; it stays off, also after restarts, until switched on"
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
                val t0 = now()
                TvKeys.generate()
                lines += "Key generated in ${now() - t0} ms, ${TvKeys.securityLevel()}"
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
        val report = diagnostics(this) + "\n=== Runtime ===\n" + onMain(::summary) + "\n\n=== Log ===\n" + AppLog.read(this)
        val result = runCatching {
            val request = Request.Builder().url("${BuildConfig.SERVER_URL}/poc/report")
                .post(report.toRequestBody("text/plain; charset=utf-8".toMediaType())).build()
            Net.plain.newCall(request).execute().use { "HTTP ${it.code} ${it.body?.string().orEmpty().trim()}" }
        }.getOrElse { describe(it) }
        return "Report sent: $result"
    }
}
