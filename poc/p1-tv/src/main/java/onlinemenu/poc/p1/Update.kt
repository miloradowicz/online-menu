package onlinemenu.poc.p1

import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInstaller
import android.os.Build
import android.os.SystemClock
import okhttp3.Request
import org.json.JSONObject
import java.io.File
import java.security.MessageDigest

/**
 * Self-update, as in SPEC §11.12: download the APK from the server, check it against the hash the
 * server sends, install it with PackageInstaller. Android asks the user to confirm unless it allows
 * the app to update itself silently (Android 12+, when the app installed itself last time).
 */
object Update {
    /** Runs on a background thread; reports through [AppLog]. */
    fun downloadAndInstall(context: Context) {
        val log = { m: String -> AppLog.write(context, m) }
        try {
            // First ask which version the server has: download only a newer one.
            val offered = Net.plain.newCall(Request.Builder().url("${BuildConfig.SERVER_URL}/poc/apk/version").build()).execute().use { r ->
                val text = r.body?.string().orEmpty().trim()
                if (!r.isSuccessful) {
                    log("Update: HTTP ${r.code} $text")
                    return
                }
                JSONObject(text)
            }
            val version = offered.getInt("versionCode")
            if (version <= BuildConfig.VERSION_CODE) {
                log("Update: the server has version $version, this is ${BuildConfig.VERSION_CODE}: nothing to do")
                return
            }
            val expected = offered.getString("sha256")
            log("Update: version $version available (this is ${BuildConfig.VERSION_CODE}); downloading")

            val file = File(context.cacheDir, "update.apk")
            val sum = MessageDigest.getInstance("SHA-256")
            Net.plain.newCall(Request.Builder().url("${BuildConfig.SERVER_URL}/poc/apk").build()).execute().use { r ->
                if (!r.isSuccessful) {
                    log("Update: HTTP ${r.code} ${r.body?.string().orEmpty().trim()}")
                    return
                }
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
            if (actual != expected) {
                log("Update: hash mismatch (got $actual, server said $expected; the build may have changed meanwhile): discarded")
                file.delete()
                return
            }
            log("Update: downloaded ${file.length() / 1024} KB, hash OK; installing")

            val installer = context.packageManager.packageInstaller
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
                session.commit(PendingIntent.getBroadcast(context, id, status, flags).intentSender)
            }
            file.delete()
        } catch (e: Exception) {
            log("Update failed: ${describe(e)}")
        }
    }

    /** Install progress from PackageInstaller. */
    class StatusReceiver : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            val status = intent.getIntExtra(PackageInstaller.EXTRA_STATUS, PackageInstaller.STATUS_FAILURE)
            val message = intent.getStringExtra(PackageInstaller.EXTRA_STATUS_MESSAGE)
            when (status) {
                PackageInstaller.STATUS_PENDING_USER_ACTION -> {
                    AppLog.write(context, "Update: Android asks for confirmation")
                    @Suppress("DEPRECATION")
                    val confirm = intent.getParcelableExtra<Intent>(Intent.EXTRA_INTENT)
                    confirm?.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)?.let(context::startActivity)
                }
                PackageInstaller.STATUS_SUCCESS -> AppLog.write(context, "Update: installed")
                else -> AppLog.write(context, "Update: status $status ($message)")
            }
        }
    }

    /** After an update Android doesn't restart the app; SPEC §11.12 wants it to. Does this work here? */
    class ReplacedReceiver : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            AppLog.write(context, "Updated to version ${BuildConfig.VERSION_CODE}; trying to start the app from the background")
            val start = Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                .putExtra(MainActivity.STARTED_BY, SystemClock.elapsedRealtime()) // time since boot: TV clock changes don't matter
            runCatching { context.startActivity(start) }
                .onFailure { AppLog.write(context, "Start from the background failed: ${describe(it)}") }
            // If it was blocked silently, the next "App started" line shows up only when opened by hand.
        }
    }
}
