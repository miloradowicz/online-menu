package onlinemenu.poc.p1

import android.content.Context
import java.time.Instant

/**
 * The last known server time (SPEC §9.4): persisted, only ever moves forward, and starts at the
 * app's build time. The TV judges certificate dates against this, never against its own clock.
 */
class Store(context: Context) {
    private val prefs = context.getSharedPreferences("p1", Context.MODE_PRIVATE)

    val serverTime: Long
        get() = maxOf(prefs.getLong("serverTime", 0L), BuildConfig.BUILD_TIME)

    /** Takes an RFC 3339 time from the server; anything earlier than the stored time is ignored. */
    fun updateServerTime(rfc3339: String) {
        val t = try {
            Instant.parse(rfc3339).toEpochMilli()
        } catch (e: Exception) {
            return
        }
        synchronized(this) {
            if (t > serverTime) prefs.edit().putLong("serverTime", t).apply()
        }
    }
}
