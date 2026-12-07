package onlinemenu.poc.p1

import android.graphics.Bitmap
import android.media.Image
import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.os.Build
import android.os.SystemClock
import android.view.Surface
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File

/**
 * PoC P5, mode 3: a still picture shown through the video layer. The picture is encoded on the TV as a
 * short H.264 clip of identical frames (later frames refine the first), then decoded onto a SurfaceView.
 * On many TV chips decoded video goes to its own hardware plane at the panel's resolution, bypassing
 * the interface's 720p composition. The clip carries its codec configuration in-band, so it can be saved
 * to a file and played again after a restart without encoding.
 */
object VideoFrame {
    private const val MIME = MediaFormat.MIMETYPE_VIDEO_AVC
    private const val FRAMES = 10
    private const val FRAME_US = 1_000_000L
    private const val TIMEOUT_US = 10_000L

    class Encoded(val width: Int, val height: Int, val samples: List<Sample>, val info: String)
    class Sample(val data: ByteArray, val flags: Int, val timeUs: Long)

    /** The encoder's name, so it can go into the picture's title before encoding. */
    fun encoderName(): String = MediaCodec.createEncoderByType(MIME).run { val n = name; release(); n }

    /** Encodes [bitmap] as [frames] identical frames. Blocks; run off the main thread. */
    fun encode(bitmap: Bitmap, frames: Int = FRAMES): Encoded {
        val w = bitmap.width
        val h = bitmap.height
        val t0 = SystemClock.elapsedRealtime()
        val (y, u, v) = toYuv420(bitmap)
        val codec = MediaCodec.createEncoderByType(MIME)
        try {
            val caps = codec.codecInfo.getCapabilitiesForType(MIME).encoderCapabilities!!
            val format = MediaFormat.createVideoFormat(MIME, w, h).apply {
                setInteger(MediaFormat.KEY_COLOR_FORMAT, MediaCodecInfo.CodecCapabilities.COLOR_FormatYUV420Flexible)
                // One frame per second: the whole 40 Mbit/s budget goes to each frame. The first frame is a
                // key frame; the following ones refine it.
                setInteger(MediaFormat.KEY_FRAME_RATE, 1)
                setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, frames)
                setInteger(MediaFormat.KEY_BIT_RATE, 40_000_000)
                // Cap the quantiser (Android 12+; encoders may ignore it): low = close to lossless.
                if (Build.VERSION.SDK_INT >= 31) setInteger(MediaFormat.KEY_VIDEO_QP_MAX, 12)
            }
            val mode = if (caps.isBitrateModeSupported(MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_CQ)) {
                format.setInteger(MediaFormat.KEY_BITRATE_MODE, MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_CQ)
                format.setInteger(MediaFormat.KEY_QUALITY, caps.qualityRange.upper)
                "constant quality ${caps.qualityRange.upper}"
            } else {
                "40 Mbit/s"
            }
            codec.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
            codec.start()

            val samples = mutableListOf<Sample>()
            var fed = 0
            var inputDone = false
            val info = MediaCodec.BufferInfo()
            while (true) {
                if (!inputDone) {
                    val i = codec.dequeueInputBuffer(TIMEOUT_US)
                    if (i >= 0) {
                        if (fed < frames) {
                            val image = codec.getInputImage(i) ?: error("encoder gave no input image")
                            fillImage(image, w, h, y, u, v)
                            codec.queueInputBuffer(i, 0, w * h * 3 / 2, fed * FRAME_US, 0)
                            fed++
                        } else {
                            codec.queueInputBuffer(i, 0, 0, fed * FRAME_US, MediaCodec.BUFFER_FLAG_END_OF_STREAM)
                            inputDone = true
                        }
                    }
                }
                val o = codec.dequeueOutputBuffer(info, TIMEOUT_US)
                if (o >= 0) {
                    if (info.size > 0) {
                        val bytes = ByteArray(info.size)
                        codec.getOutputBuffer(o)!!.apply { position(info.offset); get(bytes) }
                        // Codec configuration (SPS/PPS) is kept as a sample, so the clip is self-contained.
                        samples += Sample(bytes, info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM.inv(), info.presentationTimeUs)
                    }
                    codec.releaseOutputBuffer(o, false)
                    if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) break
                }
            }
            val frames = samples.filter { it.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG == 0 }
            return Encoded(
                w, h, samples,
                "encoder ${codec.name}, $mode${if (Build.VERSION.SDK_INT >= 31) ", QP ≤ 12 asked" else ""}, " +
                    "1 frame/s, ${frames.size} frames (sizes ${frames.joinToString("/") { "${it.data.size / 1024}" }} KB), " +
                    "${samples.sumOf { it.data.size } / 1024} KB, ${SystemClock.elapsedRealtime() - t0} ms",
            )
        } finally {
            runCatching { codec.stop() }
            codec.release()
        }
    }

    /**
     * P2: which picture sizes the TV's encoder and decoder take (SPEC §11.7): 1366 × 768 isn't a multiple
     * of 16, portrait sizes are rotated, 4K only asked (too slow to encode for a quick test). Each size is
     * encoded as one frame and decoded without a surface. Blocks for up to a minute.
     */
    fun sizeTest(context: android.content.Context): String {
        val lines = mutableListOf<String>()
        val enc = MediaCodec.createEncoderByType(MIME)
        val encCaps = enc.codecInfo.getCapabilitiesForType(MIME).videoCapabilities!!
        lines += "Encoder ${enc.name}: alignment ${encCaps.widthAlignment} × ${encCaps.heightAlignment}, widths ${encCaps.supportedWidths}, heights ${encCaps.supportedHeights}"
        enc.release()
        val dec = MediaCodec.createDecoderByType(MIME)
        val decCaps = dec.codecInfo.getCapabilitiesForType(MIME).videoCapabilities!!
        lines += "Decoder ${dec.name}: alignment ${decCaps.widthAlignment} × ${decCaps.heightAlignment}, widths ${decCaps.supportedWidths}, heights ${decCaps.supportedHeights}"
        dec.release()
        for ((w, h) in listOf(1920 to 1080, 1366 to 768, 1280 to 720, 1080 to 1920, 768 to 1366, 3840 to 2160)) {
            val asked = "encoder ${if (encCaps.isSizeSupported(w, h)) "takes it" else "REFUSES it"}, decoder ${if (decCaps.isSizeSupported(w, h)) "takes it" else "REFUSES it"}"
            if (w * h > 1920 * 1088) {
                lines += "$w × $h: $asked (only asked)"
                continue
            }
            lines += "$w × $h: $asked; " + try {
                val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
                drawPattern(android.graphics.Canvas(bmp), w, h, "Size test $w × $h")
                val e = encode(bmp, frames = 1)
                bmp.recycle()
                "encoded: ${e.info}; ${decodedSize(e)}"
            } catch (t: Throwable) {
                "FAILED: ${describe(t)}"
            }
        }
        AppLog.write(context, "Encoder sizes:\n" + lines.joinToString("\n"))
        return lines.joinToString("\n")
    }

    /** Decodes [e] without a surface: the size the decoder puts out, and the part it says to show. */
    private fun decodedSize(e: Encoded): String {
        val c = MediaCodec.createDecoderByType(MIME)
        try {
            c.configure(MediaFormat.createVideoFormat(MIME, e.width, e.height), null, null, 0)
            c.start()
            val info = MediaCodec.BufferInfo()
            var next = 0
            var size = "no output format"
            var frames = 0
            val deadline = SystemClock.elapsedRealtime() + 10_000
            while (SystemClock.elapsedRealtime() < deadline) {
                if (next <= e.samples.size) {
                    val i = c.dequeueInputBuffer(TIMEOUT_US)
                    if (i >= 0) {
                        if (next < e.samples.size) {
                            val s = e.samples[next]
                            c.getInputBuffer(i)!!.apply { clear(); put(s.data) }
                            c.queueInputBuffer(i, 0, s.data.size, s.timeUs, s.flags)
                        } else {
                            c.queueInputBuffer(i, 0, 0, 0, MediaCodec.BUFFER_FLAG_END_OF_STREAM)
                        }
                        next++
                    }
                }
                val o = c.dequeueOutputBuffer(info, TIMEOUT_US)
                if (o == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                    val f = c.outputFormat
                    size = "${f.getInteger(MediaFormat.KEY_WIDTH)} × ${f.getInteger(MediaFormat.KEY_HEIGHT)}"
                    if (f.containsKey("crop-right")) {
                        size += ", shown ${f.getInteger("crop-right") - f.getInteger("crop-left") + 1} × ${f.getInteger("crop-bottom") - f.getInteger("crop-top") + 1}"
                    }
                } else if (o >= 0) {
                    if (info.size > 0) frames++
                    c.releaseOutputBuffer(o, false)
                    if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) break
                }
            }
            return "decoded by ${c.name}: $frames frame(s), $size"
        } finally {
            runCatching { c.stop() }
            c.release()
        }
    }

    fun save(e: Encoded, file: File) {
        file.parentFile?.mkdirs()
        val tmp = File(file.path + ".tmp")
        DataOutputStream(tmp.outputStream().buffered()).use { out ->
            out.writeInt(e.width)
            out.writeInt(e.height)
            out.writeUTF(e.info)
            out.writeInt(e.samples.size)
            for (s in e.samples) {
                out.writeInt(s.flags)
                out.writeLong(s.timeUs)
                out.writeInt(s.data.size)
                out.write(s.data)
            }
        }
        tmp.renameTo(file)
    }

    fun load(file: File): Encoded? {
        if (!file.exists()) return null
        return DataInputStream(file.inputStream().buffered()).use { input ->
            val w = input.readInt()
            val h = input.readInt()
            val info = input.readUTF()
            val samples = List(input.readInt()) {
                val flags = input.readInt()
                val time = input.readLong()
                val data = ByteArray(input.readInt()).also { input.readFully(it) }
                Sample(data, flags, time)
            }
            Encoded(w, h, samples, info)
        }
    }

    /**
     * Shows clips on one surface. [play] with `fresh = false` reuses the running decoder (flushed after the
     * previous clip, which should leave the old picture up until the new one is decoded); `fresh = true`
     * replaces the decoder. Call from one thread only.
     */
    class Player(private val surface: Surface, private val stop: () -> Boolean, private val log: (String) -> Unit) {
        private var codec: MediaCodec? = null

        /** Plays [e] to its end; the last frame stays on screen. Returns ms until the first frame was rendered. */
        fun play(e: Encoded, fresh: Boolean): Long {
            val t0 = SystemClock.elapsedRealtime()
            var c = codec
            if (fresh || c == null) {
                release()
                c = MediaCodec.createDecoderByType(MIME)
                c.configure(MediaFormat.createVideoFormat(MIME, e.width, e.height), surface, null, 0)
                c.start()
                codec = c
                log("decoder ${c.name} started")
            } else {
                c.flush()
            }
            val info = MediaCodec.BufferInfo()
            var next = 0
            var first = -1L
            var rendered = 0
            while (!stop()) {
                if (next <= e.samples.size) {
                    val i = c.dequeueInputBuffer(TIMEOUT_US)
                    if (i >= 0) {
                        if (next < e.samples.size) {
                            val s = e.samples[next]
                            c.getInputBuffer(i)!!.apply { clear(); put(s.data) }
                            c.queueInputBuffer(i, 0, s.data.size, s.timeUs, s.flags)
                        } else {
                            c.queueInputBuffer(i, 0, 0, 0, MediaCodec.BUFFER_FLAG_END_OF_STREAM)
                        }
                        next++
                    }
                }
                val o = c.dequeueOutputBuffer(info, TIMEOUT_US)
                if (o == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                    val f = c.outputFormat
                    log("decoder output ${f.getInteger(MediaFormat.KEY_WIDTH)} × ${f.getInteger(MediaFormat.KEY_HEIGHT)}")
                } else if (o >= 0) {
                    val render = info.size > 0
                    c.releaseOutputBuffer(o, render)
                    if (render) {
                        rendered++
                        if (first < 0) first = SystemClock.elapsedRealtime() - t0
                    }
                    if (info.flags and MediaCodec.BUFFER_FLAG_END_OF_STREAM != 0) break
                }
            }
            log("played ${if (fresh) "on a new decoder" else "on the same decoder"}: first frame after $first ms, $rendered frames, done after ${SystemClock.elapsedRealtime() - t0} ms")
            return first
        }

        fun release() {
            codec?.let { runCatching { it.stop() }; it.release() }
            codec = null
        }
    }

    private fun toYuv420(b: Bitmap): Triple<ByteArray, ByteArray, ByteArray> {
        val w = b.width
        val h = b.height
        val px = IntArray(w * h)
        b.getPixels(px, 0, w, 0, 0, w, h)
        val y = ByteArray(w * h)
        val u = ByteArray(w / 2 * (h / 2))
        val v = ByteArray(w / 2 * (h / 2))
        // BT.601 limited range, which decoders assume by default.
        for (i in px.indices) {
            val c = px[i]
            val r = c shr 16 and 0xff
            val g = c shr 8 and 0xff
            val bl = c and 0xff
            y[i] = (((66 * r + 129 * g + 25 * bl + 128) shr 8) + 16).toByte()
        }
        for (row in 0 until h / 2) for (col in 0 until w / 2) {
            val c = px[row * 2 * w + col * 2]
            val r = c shr 16 and 0xff
            val g = c shr 8 and 0xff
            val bl = c and 0xff
            u[row * (w / 2) + col] = (((-38 * r - 74 * g + 112 * bl + 128) shr 8) + 128).toByte()
            v[row * (w / 2) + col] = (((112 * r - 94 * g - 18 * bl + 128) shr 8) + 128).toByte()
        }
        return Triple(y, u, v)
    }

    private fun fillImage(img: Image, w: Int, h: Int, y: ByteArray, u: ByteArray, v: ByteArray) {
        val planes = img.planes
        val yp = planes[0]
        val yb = yp.buffer
        for (row in 0 until h) {
            if (yp.pixelStride == 1) {
                yb.position(row * yp.rowStride)
                yb.put(y, row * w, w)
            } else {
                for (col in 0 until w) yb.put(row * yp.rowStride + col * yp.pixelStride, y[row * w + col])
            }
        }
        for ((plane, data) in listOf(planes[1] to u, planes[2] to v)) {
            val buf = plane.buffer
            for (row in 0 until h / 2) for (col in 0 until w / 2) {
                buf.put(row * plane.rowStride + col * plane.pixelStride, data[row * (w / 2) + col])
            }
        }
    }
}
