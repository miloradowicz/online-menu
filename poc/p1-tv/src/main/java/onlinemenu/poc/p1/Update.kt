package onlinemenu.poc.p1

import android.app.Activity
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import okhttp3.Request
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.security.MessageDigest
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.concurrent.thread

/**
 * Automatic self-update (a rule for every PoC app, `poc/README.md`; SPEC §11.12). The app asks the server
 * which build it has whenever its control stream opens and whenever the server announces a new build
 * (push, then pull: no polling, SPEC §1.4). It downloads a newer one, checks it against the server's
 * hash and installs it with PackageInstaller; the app then restarts itself. Nobody presses anything,
 * except where Android insists on a confirmation: always on Android 11; the first update after another
 * app (a USB file manager) installed this one, after which updates are silent (Android 12+); on some
 * models every update (seen on the second TV, 2026-12-05). Since P2 the confirmation waits behind the
 * menu's "Update available" note until someone presses OK (SPEC §11.12). A check that fails is retried
 * with [retryDelay] until it gets an answer.
 */
object Update {
    /** How long Android's answer to an installation is awaited (e.g. a confirmation nobody answers). */
    private const val ANSWER_WAIT_MS = 10 * 60_000L
    /** How long a declined or failed installation waits before it is tried again. */
    private const val RETRY_AFTER_MS = 10 * 60_000L

    private val busy = AtomicBoolean(false) // a check is running (it retries until it gets an answer)
    @Volatile private var again = false // asked again while busy: check once more afterwards
    @Volatile private var installingSince = 0L // elapsedRealtime of the last commit; 0 = no answer awaited
    @Volatile private var retryAt = 0L // elapsedRealtime before which no installation is tried

    /**
     * Android's confirmation screen for an installation, while it waits for someone (P2, SPEC §11.12): the
     * menu shows "Update available", and OK opens it. It never opens by itself over the menu.
     */
    @Volatile private var confirmation: Intent? = null

    val confirmationPending: Boolean get() = confirmation != null

    /** OK on the menu: opens Android's confirmation screen. */
    fun openConfirmation(activity: Activity): String {
        val c = confirmation ?: return "Update: nothing waits for a confirmation"
        return runCatching { activity.startActivity(c); "Update: OK pressed, Android's confirmation screen opened" }
            .getOrElse { "Update: the confirmation screen couldn't be opened: ${describe(it)}" }
    }

    /** Checks for a newer build in the background; any thread. */
    fun check(context: Context) {
        again = true
        if (!busy.compareAndSet(false, true)) return
        val app = context.applicationContext
        thread(isDaemon = true, name = "update") {
            try {
                while (again) {
                    again = false
                    var attempt = 0
                    var failed = false
                    while (!checkOnce(app, logFailure = !failed)) {
                        failed = true
                        Thread.sleep(retryDelay(attempt++))
                    }
                    if (failed) AppLog.write(app, "Update check works again")
                }
            } finally {
                busy.set(false)
                if (again) check(app)
            }
        }
    }

    /** One check. False: it failed for a reason that may pass (network, a build caught halfway). */
    private fun checkOnce(context: Context, logFailure: Boolean): Boolean {
        val now = SystemClock.elapsedRealtime()
        if (confirmation != null) return true // waits for someone to press OK (an older build gets updated afterwards)
        if (installingSince != 0L && now - installingSince < ANSWER_WAIT_MS) return true // Android's answer is awaited
        if (now < retryAt) return true // after a declined or failed installation; a timer checks again
        val log = { m: String -> AppLog.write(context, m) }
        val file = File(context.cacheDir, "update.apk")
        try {
            val offered = Net.plain.newCall(Request.Builder().url("${BuildConfig.SERVER_URL}/poc/apk/version").build()).execute().use { r ->
                val text = r.body?.string().orEmpty().trim()
                if (!r.isSuccessful) throw IOException("HTTP ${r.code} $text")
                JSONObject(text)
            }
            val version = offered.optInt("versionCode")
            if (version <= BuildConfig.VERSION_CODE) return true
            log("Update: version $version available (this is ${BuildConfig.VERSION_CODE}); downloading")
            val sum = MessageDigest.getInstance("SHA-256")
            Net.plain.newCall(Request.Builder().url("${BuildConfig.SERVER_URL}/poc/apk").build()).execute().use { r ->
                if (!r.isSuccessful) throw IOException("HTTP ${r.code} ${r.body?.string().orEmpty().trim()}")
                r.body!!.byteStream().use { input ->
                    file.outputStream().use { out ->
                        val buf = ByteArray(64 * 1024)
                        while (true) {
                            val n = input.read(buf)
                            if (n < 0) break
                            sum.update(buf, 0, n)
                            out.write(buf, 0, n)
                        }
                    }
                }
            }
            val actual = sum.digest().joinToString("") { "%02x".format(it) }
            if (actual != offered.optString("sha256")) {
                log("Update: hash mismatch (the build may have changed meanwhile): discarded, trying again")
                return false
            }
            // The version file and the APK are read separately: install only what really is newer, so a
            // build caught halfway can't make the app reinstall itself over and over.
            val inFile = context.packageManager.getPackageArchiveInfo(file.path, 0)?.longVersionCode
            if (inFile == null || inFile <= BuildConfig.VERSION_CODE) {
                log("Update: the downloaded APK is version $inFile, not newer: discarded, trying again")
                return false
            }
            log("Update: downloaded ${file.length() / 1024} KB, hash OK; installing")
            install(context, file)
            return true
        } catch (e: Exception) {
            if (logFailure) log("Update check failed: ${describe(e)}; retrying by itself, not logged again until it works")
            return false
        } finally {
            file.delete()
        }
    }

    private fun install(context: Context, file: File) {
        val installer = context.packageManager.packageInstaller
        // Sessions of an earlier process (e.g. one whose confirmation was never answered) are dropped.
        val old = installer.mySessions
        old.forEach { runCatching { installer.abandonSession(it.sessionId) } }
        if (old.isNotEmpty()) AppLog.write(context, "Update: ${old.size} unfinished installation(s) of an earlier process dropped")
        val params = PackageInstaller.SessionParams(PackageInstaller.SessionParams.MODE_FULL_INSTALL).apply {
            setAppPackageName(context.packageName)
            if (Build.VERSION.SDK_INT >= 31) setRequireUserAction(PackageInstaller.SessionParams.USER_ACTION_NOT_REQUIRED)
        }
        val id = installer.createSession(params)
        installer.openSession(id).use { session ->
            file.inputStream().use { input ->
                session.openWrite("app.apk", 0, file.length()).use { out ->
                    input.copyTo(out)
                    session.fsync(out)
                }
            }
            val flags = PendingIntent.FLAG_UPDATE_CURRENT or (if (Build.VERSION.SDK_INT >= 31) PendingIntent.FLAG_MUTABLE else 0)
            val status = Intent(context, StatusReceiver::class.java) // explicit: required for a mutable PendingIntent
            installingSince = SystemClock.elapsedRealtime()
            session.commit(PendingIntent.getBroadcast(context, id, status, flags).intentSender)
        }
    }

    /** Install progress from PackageInstaller. */
    class StatusReceiver : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            val status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)
            val message = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE)
            when (status) {
                PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                    @Suppress("DEPRECATION")
                    val confirm = intent.getParcelableExtra<Intent>(Intent.EXTRA_INTENT)
                    val screen = confirm?.component?.flattenToShortString() ?: confirm?.action
                    AppLog.write(context, "Update: Android asks for confirmation (screen $screen); the menu shows \"Update available\", OK opens it")
                    confirmation = confirm?.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                PackageInstaller.STATUS_SUCCESS -> {
                    installingSince = 0L
                    confirmation = null
                    AppLog.write(context, "Update: installed")
                }
                else -> {
                    installingSince = 0L
                    confirmation = null
                    retryAt = SystemClock.elapsedRealtime() + RETRY_AFTER_MS
                    AppLog.write(context, "Update: status $status ($message); trying again in 10 minutes")
                    val app = context.applicationContext
                    Handler(Looper.getMainLooper()).postDelayed({ check(app) }, RETRY_AFTER_MS + 1000)
                }
            }
        }
    }

    /**
     * After an update Android doesn't restart the app; SPEC §11.12 wants it to. The service starts, and
     * brings the menu up (and logs whether that worked).
     */
    class ReplacedReceiver : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            AppLog.write(context, "Updated to version ${BuildConfig.VERSION_CODE}; starting the service")
            MenuService.start(context, MenuService.BY_UPDATE)
        }
    }
}
