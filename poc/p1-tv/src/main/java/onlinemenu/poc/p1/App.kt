package onlinemenu.poc.p1

import android.app.Activity
import android.app.AlarmManager
import android.app.Application
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.util.Log
import java.io.File
import java.util.Date

/**
 * PoC P2: the process. Whatever starts it (launcher, boot, update, crash restart, Android restarting the
 * service), this runs first: the store, the crash record with its scheduled restart, and the count of
 * our screens that are shown (SPEC §11.11).
 */
class App : Application() {
    override fun onCreate() {
        super.onCreate()
        Net.store = Store(this)
        AppLog.write(this, "=== Process started (version ${BuildConfig.VERSION_CODE}, device up ${hms(SystemClock.elapsedRealtime())}, " +
            "device clock ${Date()}) ===")
        val crash = File(filesDir, "crash.txt")
        if (crash.exists()) {
            AppLog.write(this, "=== PREVIOUS CRASH ===\n" + crash.readText() + "=== end of crash ===")
            crash.delete()
        }
        AppLog.write(this, runCatching { exitReasons(this) }.getOrElse { "Exit reasons: ${describe(it)}" })
        val previous = Thread.getDefaultUncaughtExceptionHandler()
        Thread.setDefaultUncaughtExceptionHandler { thread, e ->
            runCatching { crash.writeText("${Date()} on thread ${thread.name}\n${Log.getStackTraceString(e)}\n") }
            runCatching { scheduleRestart(this) }
            AppLog.flush()
            previous?.uncaughtException(thread, e)
        }
        registerActivityLifecycleCallbacks(Visibility)
        MainWatch.start(this)
    }

    /** SPEC §11.3, "Crash": a restart a few seconds after the process died, which brings the menu up. */
    private fun scheduleRestart(context: Context) {
        val am = context.getSystemService(AlarmManager::class.java)
        val pi = PendingIntent.getBroadcast(context, 0, Intent(context, RestartReceiver::class.java), PendingIntent.FLAG_IMMUTABLE)
        val at = SystemClock.elapsedRealtime() + 3000
        if (Build.VERSION.SDK_INT < 31 || am.canScheduleExactAlarms()) {
            am.setExactAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, at, pi)
        } else {
            am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, at, pi)
        }
    }
}

/**
 * "Our screen shown / not shown" (SPEC §11.11): the number of our activities that are started. Moving
 * from one of our screens to another starts the next before stopping the last, so it never blips to 0.
 * Main thread only.
 */
object Visibility : Application.ActivityLifecycleCallbacks {
    @Volatile
    var started = 0
        private set
    var listener: (() -> Unit)? = null

    override fun onActivityStarted(activity: Activity) {
        started++
        listener?.invoke()
    }

    override fun onActivityStopped(activity: Activity) {
        started = maxOf(0, started - 1)
        listener?.invoke()
    }

    override fun onActivityCreated(activity: Activity, savedInstanceState: Bundle?) {}
    override fun onActivityResumed(activity: Activity) {}
    override fun onActivityPaused(activity: Activity) {}
    override fun onActivitySaveInstanceState(activity: Activity, outState: Bundle) {}
    override fun onActivityDestroyed(activity: Activity) {}
}

/**
 * The last event that should bring the menu up (screen on, a bring-to-front request), so the screen can
 * log how long the menu took. Every line also carries the device's uptime: after a boot, that is the time
 * from power-on.
 */
object Timing {
    @Volatile private var event: String? = null
    @Volatile private var at = 0L

    fun mark(event: String) {
        this.event = event
        at = SystemClock.elapsedRealtime()
    }

    /** ", 1234 ms after <event>" while the event is under 2 minutes old; always ", device up h:mm:ss". */
    fun since(): String {
        val now = SystemClock.elapsedRealtime()
        val e = event
        val after = if (e != null && now - at < 120_000) ", ${now - at} ms after $e" else ""
        return "$after, device up ${hms(now)}"
    }
}

/**
 * PoC diagnostics: logs every time the main thread was blocked for more than 0.5 s, with its stack once
 * a block passes 1 s, so a late screen or picture can be traced to its cause. Measured in uptime, which
 * stops while the CPU sleeps: a standby isn't a block.
 */
object MainWatch {
    private const val TICK_MS = 100L
    @Volatile private var lastTick = 0L
    @Volatile private var stalls = 0
    @Volatile private var longest = 0L

    fun start(context: Context) {
        val app = context.applicationContext
        val main = android.os.Handler(android.os.Looper.getMainLooper())
        lastTick = SystemClock.uptimeMillis()
        val tick = object : Runnable {
            override fun run() {
                lastTick = SystemClock.uptimeMillis()
                main.postDelayed(this, TICK_MS)
            }
        }
        main.post(tick)
        kotlin.concurrent.thread(name = "main-watch", isDaemon = true) {
            var stack: String? = null
            var blockedFrom = 0L
            while (true) {
                Thread.sleep(TICK_MS)
                val now = SystemClock.uptimeMillis()
                val gap = now - lastTick - TICK_MS
                if (gap > 500) {
                    if (blockedFrom == 0L) blockedFrom = lastTick
                    if (gap > 1000 && stack == null) {
                        stack = android.os.Looper.getMainLooper().thread.stackTrace.take(25).joinToString("\n") { "\tat $it" }
                    }
                } else if (blockedFrom != 0L) {
                    val ms = now - blockedFrom
                    stalls++
                    longest = maxOf(longest, ms)
                    AppLog.write(app, "Main thread blocked for $ms ms (device up ${hms(SystemClock.elapsedRealtime())})" + (stack?.let { ", stack after 1 s:\n$it" } ?: ""))
                    blockedFrom = 0L
                    stack = null
                }
            }
        }
    }

    fun summary(): String = if (stalls == 0) "never blocked > 0.5 s" else "blocked > 0.5 s $stalls times, longest $longest ms"
}

fun hms(ms: Long): String {
    val s = ms / 1000
    return "%d:%02d:%02d".format(s / 3600, s / 60 % 60, s % 60)
}

/** SPEC §11.3, "Boot": starts the service, which brings the menu up. Some firmwares send their own action. */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        AppLog.write(context, "Boot broadcast ${intent.action} (device up ${hms(SystemClock.elapsedRealtime())})")
        MenuService.start(context, MenuService.BY_BOOT)
    }
}

/** The restart scheduled by the crash handler (App). */
class RestartReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        AppLog.write(context, "Restart after a crash: starting the service")
        MenuService.start(context, MenuService.BY_CRASH)
    }
}
