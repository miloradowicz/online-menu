package onlinemenu.poc.p1

import android.content.Context
import java.io.File
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

/**
 * The PoC's log, kept in a file so it survives the app being closed, crashing or updated (there is
 * no adb to read Android's own log). The screen shows it while open. The file is written by one writer
 * thread, so logging never makes the caller wait: the main thread waited 1.85 s for the file once
 * (MainWatch, 2026-12-07). The crash handler calls [flush] so the last lines before a crash are kept.
 */
object AppLog {
    private val clock = SimpleDateFormat("HH:mm:ss", Locale.ROOT)
    private val writer = Executors.newSingleThreadExecutor { Thread(it, "log-writer").apply { isDaemon = true } }

    /** The screen, while it is open; called on any thread. */
    @Volatile
    var sink: ((String) -> Unit)? = null

    /** The screen, while it is open: the log was cleared. Any thread. */
    @Volatile
    var cleared: (() -> Unit)? = null

    fun file(context: Context) = File(context.filesDir, "log.txt")

    fun write(context: Context, message: String) {
        val line = synchronized(clock) { clock.format(Date()) } + "  " + message.trimEnd() + "\n"
        val app = context.applicationContext
        writer.execute {
            runCatching {
                val f = file(app)
                f.appendText(line)
                if (f.length() > 300_000) f.writeText(f.readText().takeLast(150_000))
            }
        }
        sink?.invoke(line)
    }

    /** Blocks until everything logged so far is in the file. Not on the main thread. */
    fun read(context: Context): String {
        val app = context.applicationContext
        return writer.submit<String> { runCatching { file(app).readText() }.getOrDefault("") }.get()
    }

    fun clear(context: Context) {
        val app = context.applicationContext
        writer.submit { file(app).delete() }.get()
        cleared?.invoke()
    }

    /** Waits up to [ms] for the lines still queued to reach the file; for the crash handler. */
    fun flush(ms: Long = 1000) {
        runCatching { writer.submit {}.get(ms, TimeUnit.MILLISECONDS) }
    }
}
