package onlinemenu.poc.p1

import android.app.Activity
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapShader
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Rect
import android.graphics.Shader
import android.os.Bundle
import android.view.KeyEvent
import android.view.SurfaceHolder
import android.view.SurfaceView
import android.view.View
import android.view.WindowInsets
import android.view.WindowManager
import android.widget.FrameLayout
import android.widget.TextView
import android.os.SystemClock
import java.io.File
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/**
 * PoC P5 (IMPLEMENTATION_PLAN.md): can the app show an image at the panel's full resolution on a TV
 * whose interface runs at 1280 × 720? The same test pattern, drawn in turn by
 *   1  a normal view (at the interface's resolution: the baseline),
 *   2  a SurfaceView whose buffer has the panel's size (behind the window, Android's default),
 *   2b the same SurfaceView drawn on top of the window (may land on another hardware layer),
 *   3  the pattern encoded as video on the TV and decoded onto a SurfaceView (the video layer).
 * Judged by eye: at real full resolution the 1-pixel lines are even and crisp; scaled up they form
 * uneven stripes, scaled down they turn grey or show moiré.
 * Remote: OK or ► next mode, ◄ previous, Back leaves; in mode 3, ▲ / ▼ swap between pictures A and B.
 * The activity reopens in the mode last shown.
 */
class ResolutionActivity : Activity() {
    private val modes = listOf("1", "2", "2b", "3")
    private var mode = 0
    private val pictures = arrayOfNulls<VideoFrame.Encoded>(2)
    private var video: VideoMode? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        // Reopens in the mode last shown, so a restart lands straight back in mode 3.
        show(getPreferences(MODE_PRIVATE).getInt("mode", 0))
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) window.insetsController?.hide(WindowInsets.Type.systemBars())
    }

    override fun onKeyDown(keyCode: Int, event: KeyEvent): Boolean = when (keyCode) {
        KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.KEYCODE_ENTER, KeyEvent.KEYCODE_NUMPAD_ENTER, KeyEvent.KEYCODE_DPAD_RIGHT -> {
            show(mode + 1); true
        }
        KeyEvent.KEYCODE_DPAD_LEFT -> {
            show(mode - 1); true
        }
        KeyEvent.KEYCODE_DPAD_UP, KeyEvent.KEYCODE_DPAD_DOWN -> {
            video?.swap(fresh = keyCode == KeyEvent.KEYCODE_DPAD_DOWN); true
        }
        else -> super.onKeyDown(keyCode, event)
    }

    private fun show(index: Int) {
        mode = (index + modes.size) % modes.size
        getPreferences(MODE_PRIVATE).edit().putInt("mode", mode).apply()
        video = if (mode == 3) VideoMode() else null
        setContentView(
            when (mode) {
                0 -> PatternView(this)
                3 -> video!!.view
                else -> panelSurface(onTop = mode == 2)
            },
        )
    }

    /**
     * Mode 3: pictures A and B, each encoded once and saved to a file (so a restart only loads them), then
     * decoded onto a plain SurfaceView. ▲ swaps on the same decoder, ▼ on a new decoder. Everything runs
     * on one worker thread, in order.
     */
    private inner class VideoMode : SurfaceHolder.Callback {
        private val note = TextView(this@ResolutionActivity).apply {
            setTextColor(Color.WHITE)
            setBackgroundColor(0xC0000000.toInt())
            textSize = 18f
            setPadding(30, 20, 30, 20)
            text = "Mode 3: preparing…"
        }
        val view: View = FrameLayout(this@ResolutionActivity).apply {
            setBackgroundColor(Color.BLACK)
            addView(SurfaceView(context).also { it.holder.addCallback(this@VideoMode) })
            addView(note, FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, android.view.Gravity.BOTTOM))
        }
        private val stopped = AtomicBoolean(false)
        private var worker: ExecutorService? = null
        private var player: VideoFrame.Player? = null
        private var showing = 0 // 0 = A, 1 = B

        private fun say(s: String) {
            AppLog.write(this@ResolutionActivity, "Resolution test: Mode 3: $s")
            runOnUiThread { note.text = "Mode 3: $s"; note.visibility = View.VISIBLE }
        }

        private fun hideNoteSoon() = note.postDelayed({ note.visibility = View.GONE }, 4000)

        override fun surfaceChanged(holder: SurfaceHolder, format: Int, width: Int, height: Int) {}

        override fun surfaceCreated(holder: SurfaceHolder) {
            stopped.set(false)
            val w = Executors.newSingleThreadExecutor().also { worker = it }
            w.execute {
                try {
                    val t0 = SystemClock.elapsedRealtime()
                    val first = picture(showing)
                    val p = VideoFrame.Player(holder.surface, { stopped.get() }) { say(it) }.also { player = it }
                    val ms = p.play(first, fresh = true)
                    say("picture ${letter(showing)} on screen ${SystemClock.elapsedRealtime() - t0} ms after the surface appeared (first frame decoded in $ms ms). ▲ swap, same decoder · ▼ swap, new decoder")
                    runOnUiThread { hideNoteSoon() }
                    picture(1 - showing) // prepare the other one in the background
                } catch (t: Throwable) {
                    say("failed: ${describe(t)}")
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

        fun swap(fresh: Boolean) {
            val w = worker ?: return
            val pressed = SystemClock.elapsedRealtime()
            w.execute {
                try {
                    val next = 1 - showing
                    val e = picture(next)
                    val p = player ?: return@execute
                    val ms = p.play(e, fresh)
                    showing = next
                    say("swapped to ${letter(next)} on ${if (fresh) "a new" else "the same"} decoder: first frame $ms ms after decoding began, ${SystemClock.elapsedRealtime() - pressed} ms after the key")
                    runOnUiThread { hideNoteSoon() }
                } catch (t: Throwable) {
                    say("swap failed: ${describe(t)}")
                }
            }
        }

        private fun letter(i: Int) = if (i == 0) "A" else "B"

        /** Memory → file → encode (and save). Worker thread only. */
        private fun picture(i: Int): VideoFrame.Encoded {
            pictures[i]?.let { return it }
            val file = File(filesDir, "p5/picture-${letter(i)}-${BuildConfig.VERSION_CODE}.bin")
            val t0 = SystemClock.elapsedRealtime()
            VideoFrame.load(file)?.let {
                say("picture ${letter(i)} loaded from its file in ${SystemClock.elapsedRealtime() - t0} ms (${file.length() / 1024} KB)")
                pictures[i] = it
                return it
            }
            say("encoding picture ${letter(i)}…")
            val (w, h) = panelSize()
            val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
            drawPattern(
                Canvas(bmp), w, h,
                "Mode 3: video layer, picture ${letter(i)}, frame $w × $h, ${VideoFrame.encoderName()} (window ${windowSize()})",
                big = letter(i),
            )
            val e = VideoFrame.encode(bmp)
            VideoFrame.save(e, file)
            say("picture ${letter(i)}: ${e.info}; saved")
            pictures[i] = e
            return e
        }
    }

    /** The panel's size in landscape, from the display mode (1920 × 1080 on the sample). */
    private fun panelSize(): Pair<Int, Int> {
        val m = display?.mode ?: return 1920 to 1080
        return maxOf(m.physicalWidth, m.physicalHeight) to minOf(m.physicalWidth, m.physicalHeight)
    }

    private fun windowSize(): String = windowManager.currentWindowMetrics.bounds.let { "${it.width()} × ${it.height()}" }

    private fun panelSurface(onTop: Boolean): View {
        val (w, h) = panelSize()
        return SurfaceView(this).apply {
            setZOrderOnTop(onTop)
            holder.setFixedSize(w, h)
            holder.addCallback(object : SurfaceHolder.Callback {
                override fun surfaceCreated(holder: SurfaceHolder) {}
                override fun surfaceDestroyed(holder: SurfaceHolder) {}
                override fun surfaceChanged(holder: SurfaceHolder, format: Int, width: Int, height: Int) {
                    val title = "Mode ${modes[mode]}: SurfaceView ${if (onTop) "on top of" else "behind"} the window, " +
                        "buffer $width × $height (window ${windowSize()})"
                    val canvas = holder.lockCanvas() ?: return
                    try {
                        drawPattern(canvas, width, height, title)
                    } finally {
                        holder.unlockCanvasAndPost(canvas)
                    }
                    AppLog.write(context, "Resolution test: $title")
                }
            })
        }
    }

    private inner class PatternView(context: Context) : View(context) {
        override fun onDraw(canvas: Canvas) {
            val title = "Mode 1: normal view, drawn at $width × $height (the baseline)"
            drawPattern(canvas, width, height, title)
        }

        override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
            AppLog.write(context, "Resolution test: Mode 1: normal view, drawn at $w × $h")
        }
    }
}

/**
 * The test pattern, drawn pixel-exact at w × h. Line patterns are 1 buffer pixel wide; text sizes are
 * fractions of the height, so text has the same physical size in every mode and only the sharpness
 * differs.
 */
fun drawPattern(c: Canvas, w: Int, h: Int, title: String, big: String? = null) {
    c.drawColor(Color.BLACK)
    val text = Paint(Paint.ANTI_ALIAS_FLAG).apply { color = Color.WHITE }
    fun label(s: String, x: Float, y: Float, size: Float) {
        text.textSize = size
        c.drawText(s, x, y, text)
    }

    // Header: what is shown, how to judge it, the keys.
    val header = h / 7
    label(title, w * 0.01f, h * 0.045f, h * 0.035f)
    label("Full resolution: the fine lines are even and crisp. Scaled: uneven stripes, grey, or moiré.", w * 0.01f, h * 0.085f, h * 0.025f)
    label(
        "OK / ► next mode   ◄ previous   Back leaves" + if (big != null) "   ▲ swap (same decoder)   ▼ swap (new decoder)" else "",
        w * 0.01f, h * 0.12f, h * 0.025f,
    )

    // Six tiles: 3 columns × 2 rows.
    val margin = h / 60
    val tileW = w / 3
    val tileH = (h - header) / 2
    fun tile(col: Int, row: Int) = Rect(col * tileW + margin, header + row * tileH + margin + h / 30, (col + 1) * tileW - margin, header + (row + 1) * tileH - margin)
    fun caption(r: Rect, s: String) = label(s, r.left.toFloat(), r.top - h / 120f, h * 0.022f)

    // Repeating pixel patterns through a bitmap shader, without filtering: exact per buffer pixel.
    fun patternTile(r: Rect, pw: Int, ph: Int, on: (Int, Int) -> Boolean, name: String) {
        val bmp = Bitmap.createBitmap(pw, ph, Bitmap.Config.ARGB_8888)
        for (x in 0 until pw) for (y in 0 until ph) bmp.setPixel(x, y, if (on(x, y)) Color.WHITE else Color.BLACK)
        val p = Paint().apply { shader = BitmapShader(bmp, Shader.TileMode.REPEAT, Shader.TileMode.REPEAT); isFilterBitmap = false }
        c.drawRect(r, p)
        caption(r, name)
    }
    patternTile(tile(0, 0), 2, 1, { x, _ -> x == 0 }, "1-px vertical lines")
    patternTile(tile(1, 0), 1, 2, { _, y -> y == 0 }, "1-px horizontal lines")
    patternTile(tile(2, 0), 2, 2, { x, y -> (x + y) % 2 == 0 }, "1-px checkerboard")
    patternTile(tile(0, 1), 4, 1, { x, _ -> x < 2 }, "2-px vertical lines (crisp in every mode)")

    // Menu-like text at decreasing sizes (fractions of the screen height).
    val t = tile(1, 1)
    caption(t, "Menu text (same physical size in every mode)")
    var y = t.top + h * 0.04f
    for (frac in listOf(40, 55, 70, 90, 110)) {
        val size = h.toFloat() / frac
        label("Плов 250 сом · Лагман 220 · Манты 5 шт 180 · Kymyz 0.5 l 90", t.left.toFloat(), y, size)
        y += size * 1.6f
    }
    // Mode 3's picture letter, large in the empty part of the text tile, so a swap is obvious.
    if (big != null) label(big, t.left + t.width() * 0.4f, t.bottom - h * 0.02f, h * 0.2f)

    // Thin concentric circles: smooth at full resolution, moiré when scaled.
    val r = tile(2, 1)
    caption(r, "Thin circles")
    val ring = Paint(Paint.ANTI_ALIAS_FLAG).apply { color = Color.WHITE; style = Paint.Style.STROKE; strokeWidth = 1f }
    c.save()
    c.clipRect(r)
    var radius = 2f
    while (radius < maxOf(r.width(), r.height())) {
        c.drawCircle(r.exactCenterX(), r.exactCenterY(), radius, ring)
        radius += 3f
    }
    c.restore()

    // A 1-px frame at the very edge: if a side is missing, the image is cropped (overscan).
    val edge = Paint().apply { color = Color.WHITE; style = Paint.Style.STROKE; strokeWidth = 0f }
    c.drawRect(0.5f, 0.5f, w - 0.5f, h - 0.5f, edge)
}
