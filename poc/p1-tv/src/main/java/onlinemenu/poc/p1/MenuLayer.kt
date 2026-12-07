package onlinemenu.poc.p1

import android.app.Activity
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.os.SystemClock
import android.view.Gravity
import android.view.SurfaceHolder
import android.view.SurfaceView
import android.view.View
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.TextView
import java.io.File
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/**
 * PoC P2: the "menu", a still picture at the display's full size shown through the video layer (P5,
 * SPEC §11.7), in a normal view while it is being prepared or if the video layer fails. The prepared
 * picture is kept in a file per display size, so restarts and updates show it at once. Each time it
 * comes on screen, the log says how long that took after the screen appeared, after the event that
 * asked for the menu (screen on, a bring-to-front request) and since boot. The "Update available" note
 * (SPEC §11.12) sits in the bottom-left corner.
 */
class MenuLayer(private val activity: Activity) : SurfaceHolder.Callback {
    companion object {
        /** The prepared picture, kept while the process lives. */
        @Volatile
        private var cached: VideoFrame.Encoded? = null

        /** The display path and, for a normal view, why (SPEC §11.7, §10.7); for the status and reports. */
        @Volatile
        var path: String = "not shown yet"
            private set
    }

    private val image = ImageView(activity).apply {
        scaleType = ImageView.ScaleType.FIT_XY
        setBackgroundColor(Color.BLACK)
        visibility = View.GONE
    }
    private val note = TextView(activity).apply {
        text = "Update available · press OK to install"
        setTextColor(Color.WHITE)
        setBackgroundColor(0xC0000000.toInt())
        textSize = 16f
        setPadding(24, 12, 24, 12)
        visibility = View.GONE
    }
    val view: View = FrameLayout(activity).apply {
        addView(SurfaceView(activity).also { it.holder.addCallback(this@MenuLayer) })
        addView(image)
        addView(note, FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.BOTTOM or Gravity.START)
            .apply { setMargins(32, 0, 0, 32) })
    }

    private val stopped = AtomicBoolean(false)
    private var worker: ExecutorService? = null
    private var player: VideoFrame.Player? = null

    private fun log(m: String) = AppLog.write(activity, "Menu: $m")

    fun showUpdateNote(show: Boolean) {
        note.visibility = if (show) View.VISIBLE else View.GONE
    }

    override fun surfaceChanged(holder: SurfaceHolder, format: Int, width: Int, height: Int) {}

    override fun surfaceCreated(holder: SurfaceHolder) {
        stopped.set(false)
        val appeared = SystemClock.elapsedRealtime()
        val (pw, ph) = panelSize()
        val (iw, ih) = interfaceSize()
        if (iw >= pw && ih >= ph) {
            // SPEC §11.7: the video layer can't be sharper here, so nothing is prepared.
            path = "normal view: the interface already runs at the display size ($iw × $ih)"
            log("the interface already runs at the display size ($iw × $ih, display mode $pw × $ph): normal view, nothing prepared")
            showNormal()
            return
        }
        val w = Executors.newSingleThreadExecutor().also { worker = it }
        w.execute {
            try {
                val e = picture()
                val p = VideoFrame.Player(holder.surface, { stopped.get() }) { log(it) }.also { player = it }
                val first = p.play(e, fresh = true)
                if (stopped.get()) return@execute
                if (first < 0) error("the decoder rendered no frame")
                activity.runOnUiThread { image.visibility = View.GONE }
                path = "video layer (${e.width} × ${e.height}; interface $iw × $ih)"
                log("picture on screen through the video layer (${e.width} × ${e.height}): ${SystemClock.elapsedRealtime() - appeared} ms after the screen appeared${Timing.since()}")
            } catch (t: Throwable) {
                if (stopped.get()) return@execute
                path = "normal view: the video path failed (${describe(t)})"
                log("the video layer failed (${describe(t)}): showing the menu in a normal view")
                showNormal()
            }
        }
    }

    override fun surfaceDestroyed(holder: SurfaceHolder) {
        stopped.set(true)
        val w = worker ?: return
        runCatching { w.submit { player?.release(); player = null }.get(5, TimeUnit.SECONDS) }
        w.shutdown()
        worker = null
    }

    /** The panel's size in landscape, from the display mode. */
    private fun panelSize(): Pair<Int, Int> {
        val m = activity.display?.mode ?: return 1920 to 1080
        return maxOf(m.physicalWidth, m.physicalHeight) to minOf(m.physicalWidth, m.physicalHeight)
    }

    /** The size the app's interface is drawn at, in landscape (e.g. 1280 × 720 on a 1080p panel). */
    private fun interfaceSize(): Pair<Int, Int> {
        val b = activity.windowManager.maximumWindowMetrics.bounds
        return maxOf(b.width(), b.height()) to minOf(b.width(), b.height())
    }

    /** Memory → file → prepare (shown in a normal view meanwhile). Worker thread only. */
    private fun picture(): VideoFrame.Encoded {
        val (w, h) = panelSize()
        cached?.takeIf { it.width == w && it.height == h }?.let { return it }
        val file = File(activity.filesDir, "p2/menu-${w}x$h.bin")
        val t0 = SystemClock.elapsedRealtime()
        runCatching { VideoFrame.load(file) }.getOrNull()?.let {
            log("prepared picture loaded from its file in ${SystemClock.elapsedRealtime() - t0} ms (${file.length() / 1024} KB)")
            cached = it
            return it
        }
        log("no prepared picture for $w × $h yet: showing the menu in a normal view while it is prepared")
        val bmp = menuBitmap(w, h)
        showNormal(bmp)
        val e = VideoFrame.encode(bmp)
        VideoFrame.save(e, file)
        log("picture prepared and saved: ${e.info}")
        cached = e
        return e
    }

    private fun showNormal(bmp: Bitmap? = null) {
        val b = bmp ?: panelSize().let { (w, h) -> menuBitmap(w, h) }
        activity.runOnUiThread {
            image.setImageBitmap(b)
            image.visibility = View.VISIBLE
            log("picture on screen in a normal view${Timing.since()}")
        }
    }

    /** A menu-like picture, drawn at the panel's size. */
    private fun menuBitmap(w: Int, h: Int): Bitmap {
        val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
        val c = Canvas(bmp)
        c.drawColor(0xFF1E1A16.toInt())
        val p = Paint(Paint.ANTI_ALIAS_FLAG).apply { color = 0xFFF2E6D0.toInt() }
        p.textSize = h * 0.08f
        c.drawText("Online Menu · P2 test menu", w * 0.05f, h * 0.13f, p)
        val items = listOf(
            "Плов" to "250 сом", "Лагман" to "220 сом", "Манты, 5 шт" to "180 сом", "Шорпо" to "200 сом",
            "Самса" to "70 сом", "Чай, чайник" to "60 сом", "Kymyz 0.5 l" to "90 сом",
        )
        p.textSize = h * 0.055f
        var y = h * 0.27f
        for ((name, price) in items) {
            p.textAlign = Paint.Align.LEFT
            c.drawText(name, w * 0.08f, y, p)
            p.textAlign = Paint.Align.RIGHT
            c.drawText(price, w * 0.92f, y, p)
            y += h * 0.09f
        }
        p.textAlign = Paint.Align.LEFT
        p.textSize = h * 0.025f
        p.color = 0xFF9A8F80.toInt()
        c.drawText("Prepared on this TV at $w × $h · OK: test screen", w * 0.05f, h * 0.95f, p)
        val edge = Paint().apply { color = Color.WHITE; style = Paint.Style.STROKE; strokeWidth = 0f }
        c.drawRect(0.5f, 0.5f, w - 0.5f, h - 0.5f, edge)
        return bmp
    }
}
