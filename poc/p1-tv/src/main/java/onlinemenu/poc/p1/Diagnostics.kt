package onlinemenu.poc.p1

import android.app.Activity
import android.app.ActivityManager
import android.app.AlarmManager
import android.app.ApplicationExitInfo
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.hardware.display.DisplayManager
import android.net.Uri
import android.os.Build
import android.os.PowerManager
import android.os.SystemClock
import android.provider.Settings
import android.view.Display
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

const val ACTION_OVERLAY = Settings.ACTION_MANAGE_OVERLAY_PERMISSION
const val ACTION_INSTALL = Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES

/**
 * The facts P0 would have read with adb (IMPLEMENTATION_PLAN.md §3, P0), plus P2's: the routes that could
 * replace "Display over other apps" (home app, accessibility), exact alarms, battery optimisation. Works
 * from the service as well as from the screen.
 */
fun diagnostics(context: Context): String {
    val pm = context.packageManager
    val out = StringBuilder("=== Diagnostics ===\n")
    fun line(label: String, value: Any?) = out.append(label).append(": ").append(value).append('\n')

    line("Android", "${Build.VERSION.RELEASE} (API ${Build.VERSION.SDK_INT}), security patch ${Build.VERSION.SECURITY_PATCH}")
    line("Device", "${Build.MANUFACTURER} / ${Build.BRAND} / ${Build.MODEL} (device ${Build.DEVICE}, product ${Build.PRODUCT})")
    line("Hardware", "board ${Build.BOARD}, hardware ${Build.HARDWARE}, ABIs ${Build.SUPPORTED_ABIS.joinToString()}")
    line("Build fingerprint", Build.FINGERPRINT)
    line("Android TV (leanback)", pm.hasSystemFeature(PackageManager.FEATURE_LEANBACK))
    line("Leanback only", pm.hasSystemFeature("android.software.leanback_only"))
    line("Television feature", pm.hasSystemFeature("android.hardware.type.television"))
    line("Google Play services", runCatching { pm.getPackageInfo("com.google.android.gms", 0).versionName }.getOrElse { "absent" })
    line("Android ID", Settings.Secure.getString(context.contentResolver, Settings.Secure.ANDROID_ID))

    context.getSystemService(DisplayManager::class.java).getDisplay(Display.DEFAULT_DISPLAY)?.let { d ->
        val m = context.createDisplayContext(d).resources.displayMetrics
        line("App draws at", "${m.widthPixels} × ${m.heightPixels} (density ${m.densityDpi} dpi)")
        line("Display mode", "${d.mode.physicalWidth} × ${d.mode.physicalHeight} @ %.0f Hz".format(d.mode.refreshRate))
        line("Supported modes", d.supportedModes.joinToString { "${it.physicalWidth}×${it.physicalHeight}@%.0f".format(it.refreshRate) })
    }

    // Keystore: can it make the TV's kind of key, and where does the key live?
    line("Keystore features", "hardware keystore ${pm.hasSystemFeature("android.hardware.hardware_keystore")}, " +
        "StrongBox ${pm.hasSystemFeature(PackageManager.FEATURE_STRONGBOX_KEYSTORE)}")
    line("Keystore EC P-256 test key", keystoreTest("p1-diag", strongBox = false))
    if (pm.hasSystemFeature(PackageManager.FEATURE_STRONGBOX_KEYSTORE)) {
        line("Keystore StrongBox test key", keystoreTest("p1-diag-sb", strongBox = true))
    }

    // The two one-time permissions (SPEC §11.2): granted? can their settings screens be opened?
    line("Display over other apps", "granted ${Settings.canDrawOverlays(context)}; settings screen: ${screen(context, ACTION_OVERLAY)}")
    line("Install unknown apps", "granted ${pm.canRequestPackageInstalls()}; settings screen: ${screen(context, ACTION_INSTALL)}")
    // P2: other routes for bringing the menu to the front, if "Display over other apps" can't be granted.
    line("Default home app", pm.resolveActivity(Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME), PackageManager.MATCH_DEFAULT_ONLY)
        ?.activityInfo?.packageName ?: "none")
    line("Home app settings screen", if (Intent(Settings.ACTION_HOME_SETTINGS).resolveActivity(pm) != null) "available" else "NOT AVAILABLE")
    line("Developer options", "switched on ${Settings.Global.getInt(context.contentResolver, Settings.Global.DEVELOPMENT_SETTINGS_ENABLED, 0) == 1}; " +
        "settings screen: ${if (Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS).resolveActivity(pm) != null) "available" else "NOT AVAILABLE"}")
    line("Accessibility settings screen", if (Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS).resolveActivity(pm) != null) "available" else "NOT AVAILABLE")
    line("Exact alarms", if (Build.VERSION.SDK_INT >= 31) "allowed ${context.getSystemService(AlarmManager::class.java).canScheduleExactAlarms()}" else "allowed (before Android 12)")
    line("Battery optimisation", "ignored for this app ${context.getSystemService(PowerManager::class.java).isIgnoringBatteryOptimizations(context.packageName)}")

    // The TV's own key and certificate.
    line("TV key", if (TvKeys.hasKey()) "present, ${TvKeys.securityLevel()}, code ${TvKeys.code()}" else "none")
    line("TV certificate", TvKeys.issuedCertificate()?.let { "issued by ${it.issuerX500Principal.name}, expires ${it.notAfter}" } ?: "none")

    // Clocks: the TV's own vs the last known server time.
    line("Device clock", Date())
    line("Last known server time", Date(Net.store.serverTime).toString() +
        (Net.store.clockOffsetMs?.let { " (device clock %+d s off, measured when the last server time arrived)".format(it / 1000) } ?: ""))
    line("Device up", "${hms(SystemClock.elapsedRealtime())}, CPU asleep ${hms(SystemClock.elapsedRealtime() - SystemClock.uptimeMillis())} of it")
    line("App", "version ${BuildConfig.VERSION_CODE}, built ${Date(BuildConfig.BUILD_TIME)}, server ${BuildConfig.SERVER_URL}")
    line("Installed by", runCatching { pm.getInstallSourceInfo(context.packageName).installingPackageName }.getOrElse { "unknown ($it)" })
    return out.toString()
}

/**
 * Why the app's earlier processes ended, as Android recorded it (crash, killed after a permission
 * change, updated, …): only the ones not reported before. Answers "did it crash or was it killed?"
 */
fun exitReasons(context: Context): String {
    val am = context.getSystemService(ActivityManager::class.java)
    val prefs = context.getSharedPreferences("p1", Context.MODE_PRIVATE)
    val seen = prefs.getLong("exitsSeen", 0L)
    val exits = am.getHistoricalProcessExitReasons(context.packageName, 0, 0).filter { it.timestamp > seen }
    if (exits.isEmpty()) return "Previous process exits: none new"
    prefs.edit().putLong("exitsSeen", exits.maxOf { it.timestamp }).apply()
    val clock = SimpleDateFormat("HH:mm:ss", Locale.ROOT)
    return "Previous process exits (newest first):\n" + exits.joinToString("\n") {
        "  ${clock.format(Date(it.timestamp))}  ${exitReason(it.reason)} (${it.reason}): ${it.description ?: "-"}"
    }
}

private fun exitReason(r: Int) = when (r) {
    ApplicationExitInfo.REASON_ANR -> "ANR (not responding)"
    ApplicationExitInfo.REASON_CRASH -> "CRASH (Java/Kotlin)"
    ApplicationExitInfo.REASON_CRASH_NATIVE -> "CRASH (native)"
    ApplicationExitInfo.REASON_DEPENDENCY_DIED -> "dependency died"
    ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE -> "excessive resource usage"
    ApplicationExitInfo.REASON_EXIT_SELF -> "exited itself"
    ApplicationExitInfo.REASON_INITIALIZATION_FAILURE -> "initialisation failure"
    ApplicationExitInfo.REASON_LOW_MEMORY -> "low memory"
    ApplicationExitInfo.REASON_OTHER -> "other (system)"
    ApplicationExitInfo.REASON_PERMISSION_CHANGE -> "killed: permission changed"
    ApplicationExitInfo.REASON_SIGNALED -> "signalled (killed by the system)"
    ApplicationExitInfo.REASON_USER_REQUESTED -> "user requested (force stop / update / clear data)"
    ApplicationExitInfo.REASON_USER_STOPPED -> "user stopped"
    else -> "reason"
}

private fun keystoreTest(alias: String, strongBox: Boolean): String = try {
    val t0 = SystemClock.elapsedRealtime()
    TvKeys.generate(alias, strongBox)
    val ms = SystemClock.elapsedRealtime() - t0
    val level = TvKeys.securityLevel(alias)
    TvKeys.delete(alias)
    "OK, $level, generated in $ms ms"
} catch (e: Exception) {
    "FAILED: ${describe(e)}"
}

/** Whether the settings screen for this app resolves, with or without the app's package in the intent. */
private fun screen(context: Context, action: String): String {
    val pm = context.packageManager
    val withPackage = Intent(action, Uri.parse("package:${context.packageName}")).resolveActivity(pm) != null
    val general = Intent(action).resolveActivity(pm) != null
    return when {
        withPackage -> "opens for this app"
        general -> "only the general list opens"
        else -> "NOT AVAILABLE"
    }
}

/** Opens the settings screen; returns what happened. */
fun openSettings(activity: Activity, action: String): String {
    for (intent in listOf(Intent(action, Uri.parse("package:${activity.packageName}")), Intent(action))) {
        try {
            activity.startActivity(intent)
            return "opened ${intent.data ?: "(general list)"}"
        } catch (e: Exception) {
            // try the next form
        }
    }
    return "could not be opened"
}
