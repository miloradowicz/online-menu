package onlinemenu.poc.p1

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager

/**
 * PoC P2, launcher mode (optional per TV): the app's home entry point (HomeAlias in the manifest) is
 * switched on or off by the app itself, no permission needed. Switched on, Android offers the app as a
 * home app; someone still has to choose it (home app settings, or adb). While the app is home, the TV's own
 * launcher stays reachable from the test screen.
 */
object Launcher {
    private fun alias(context: Context) = ComponentName(context, "${context.packageName}.HomeAlias")

    fun enabled(context: Context): Boolean =
        context.packageManager.getComponentEnabledSetting(alias(context)) == PackageManager.COMPONENT_ENABLED_STATE_ENABLED

    fun set(context: Context, on: Boolean): String {
        context.packageManager.setComponentEnabledSetting(
            alias(context),
            if (on) PackageManager.COMPONENT_ENABLED_STATE_ENABLED else PackageManager.COMPONENT_ENABLED_STATE_DISABLED,
            PackageManager.DONT_KILL_APP,
        )
        return "Home entry point switched ${if (on) "on" else "off"}; ${summary(context)}"
    }

    /** The home app Android would start now: a package, "none", or the chooser ("android" / a resolver). */
    fun currentHome(context: Context): String =
        context.packageManager.resolveActivity(Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME), PackageManager.MATCH_DEFAULT_ONLY)
            ?.activityInfo?.let { "${it.packageName}/${it.name}" } ?: "none"

    fun summary(context: Context): String = "home entry point ${if (enabled(context)) "ON" else "off"}; default home ${currentHome(context)}"

    /** The TV's own launcher: the first home app that isn't this one. */
    fun tvLauncherIntent(context: Context): Intent? =
        context.packageManager.queryIntentActivities(Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME), 0)
            .map { it.activityInfo }
            .firstOrNull { it.packageName != context.packageName && it.packageName != "android" && !it.name.contains("Resolver") }
            ?.let { Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME).setClassName(it.packageName, it.name).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK) }
}
