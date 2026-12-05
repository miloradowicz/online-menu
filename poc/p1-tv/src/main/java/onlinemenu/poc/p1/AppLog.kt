package onlinemenu.poc.p1

import android.content.Context
import java.io.File
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * The PoC's log, kept in a file so it survives the app being closed, crashing or updated (there is
 * no adb to read Android's own log). The screen shows it while open.
 */
object AppLog {
    private val clock = SimpleDateFormat("HH:mm:ss", Locale.ROOT)

    /** The screen, while it is open; called on any thread. */
    @Volatile
    var sink: ((String) -> Unit)? = null

    fun file(context: Context) = File(context.filesDir, "log.txt")

    fun write(context: Context, message: String) {
        val line: String
        synchronized(this) {
            line = clock.format(Date()) + "  " + message.trimEnd() + "\n"
            runCatching {
                val f = file(context)
                f.appendText(line)
                if (f.length() > 300_000) f.writeText(f.readText().takeLast(150_000))
            }
        }
        sink?.invoke(line)
    }

    fun read(context: Context): String = synchronized(this) { runCatching { file(context).readText() }.getOrDefault("") }

    fun clear(context: Context) = synchronized(this) { file(context).delete() }
}
