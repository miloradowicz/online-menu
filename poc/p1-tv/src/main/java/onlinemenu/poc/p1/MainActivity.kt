package onlinemenu.poc.p1

import android.app.Activity
import android.content.Intent
import android.graphics.Typeface
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.view.KeyEvent
import android.view.View
import android.view.WindowInsets
import android.view.WindowManager
import android.widget.Button
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import java.util.Date
import kotlin.concurrent.thread

/**
 * The app's screen: the menu (PoC P2, [MenuLayer]) on top, and below it the PoC's test screen with a
 * button for each test and the log. OK on the menu shows the test screen (or, while an update waits for a
 * confirmation, opens Android's dialog: SPEC §11.12); Back on the test screen returns to the menu. The
 * connection lives in [MenuService], which this screen starts; the actions run there, so the PoC server
 * can run them too, with or without this screen.
 */
class MainActivity : Activity() {
    companion object {
        /** Why the screen was started, when the service brought it to the front. */
        const val REASON = "reason"

        /** How much of the log the test screen shows: a long text is slow to lay out on these TVs. */
        private const val LOG_SHOWN = 40_000

        /** The permissions as last logged, so a change (the "Install unknown apps" flow) shows in the log. */
        private var permissionsLogged: String? = null
    }

    private val main = Handler(Looper.getMainLooper())
    private val logText = StringBuilder()
    private lateinit var status: TextView
    private lateinit var logView: TextView
    private lateinit var scroll: ScrollView
    private lateinit var menu: MenuLayer
    private lateinit var testScreen: View
    private var menuShown = true

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        menu = MenuLayer(this)
        testScreen = buildTestScreen().apply { visibility = View.GONE } // hidden under the menu: no layout work
        setContentView(FrameLayout(this).apply {
            addView(testScreen)
            addView(menu.view)
        })
        // Off the main thread: reading the log file blocked it for 1.5 s (MainWatch, 2026-12-07).
        thread(name = "log-read") {
            val old = AppLog.read(applicationContext).takeLast(LOG_SHOWN)
            main.post { logText.insert(0, old) }
        }
        AppLog.sink = { line -> main.post { show(line) } }
        AppLog.cleared = { main.post { logText.clear(); logView.text = "" } }
        log("Screen created (${intent.getStringExtra(REASON)?.let { "brought to the front: $it" } ?: "launcher, recents or another app"})")
        MenuService.start(this, MenuService.BY_APP)
        tick()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        intent.getStringExtra(REASON)?.let { log("Screen brought to the front again: $it") }
        showMenu(true)
    }

    private var pausedAt = 0L

    /** Logged so a report shows when something covered the app (a confirmation dialog, another app). */
    override fun onPause() {
        super.onPause()
        pausedAt = android.os.SystemClock.elapsedRealtime()
        log("Screen: the app is covered or left (onPause)")
    }

    override fun onResume() {
        super.onResume()
        val away = if (pausedAt != 0L) " after %.1f s".format((android.os.SystemClock.elapsedRealtime() - pausedAt) / 1000.0) else ""
        log("Screen: the app is in front$away${Timing.since()}")
        pausedAt = 0L
        logPermissions()
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus) window.insetsController?.hide(WindowInsets.Type.systemBars())
        log("Screen: window focus ${if (hasFocus) "back" else "lost (a dialog, the screensaver or another window on top)"}")
    }

    override fun onDestroy() {
        AppLog.sink = null
        AppLog.cleared = null
        main.removeCallbacksAndMessages(null)
        super.onDestroy()
    }

    /** On the menu: OK shows the test screen, or opens a waiting update's confirmation. Back leaves as usual. */
    override fun dispatchKeyEvent(event: KeyEvent): Boolean {
        val ok = event.keyCode == KeyEvent.KEYCODE_DPAD_CENTER || event.keyCode == KeyEvent.KEYCODE_ENTER || event.keyCode == KeyEvent.KEYCODE_NUMPAD_ENTER
        if (menuShown) {
            if (ok) {
                if (event.action == KeyEvent.ACTION_UP) {
                    if (Update.confirmationPending) log(Update.openConfirmation(this)) else showMenu(false)
                }
                return true
            }
            if (event.keyCode == KeyEvent.KEYCODE_BACK || event.keyCode in KeyEvent.KEYCODE_VOLUME_UP..KeyEvent.KEYCODE_VOLUME_DOWN ||
                event.keyCode == KeyEvent.KEYCODE_VOLUME_MUTE
            ) return super.dispatchKeyEvent(event)
            return true // the test screen's buttons are underneath: keep keys from reaching them
        }
        if (event.keyCode == KeyEvent.KEYCODE_BACK) {
            if (event.action == KeyEvent.ACTION_UP) showMenu(true)
            return true
        }
        return super.dispatchKeyEvent(event)
    }

    private fun showMenu(show: Boolean) {
        if (show == menuShown) return
        menuShown = show
        menu.view.visibility = if (show) View.VISIBLE else View.GONE
        testScreen.visibility = if (show) View.GONE else View.VISIBLE
        if (!show) {
            logView.text = logText
            scroll.post { scroll.scrollTo(0, logView.bottom) }
        }
        log(if (show) "Screen: menu shown" else "Screen: test screen shown (Back returns to the menu)")
    }

    /** Logs the two permissions whenever they differ from the last time (SPEC §11.2). */
    private fun logPermissions() {
        val now = "Display over other apps ${Settings.canDrawOverlays(this)}, Install unknown apps ${packageManager.canRequestPackageInstalls()}"
        if (now != permissionsLogged) log("Permissions: $now" + (permissionsLogged?.let { " (were: $it)" } ?: ""))
        permissionsLogged = now
    }

    private fun buildTestScreen(): View {
        val pad = (12 * resources.displayMetrics.density).toInt()
        status = TextView(this).apply { textSize = 16f; setPadding(pad, pad, pad, pad / 2) }
        logView = TextView(this).apply { textSize = 12f; typeface = Typeface.MONOSPACE; setPadding(pad, 0, pad, pad) }
        scroll = ScrollView(this).apply { addView(logView) }

        val buttons: List<List<Pair<String, () -> Unit>>> = listOf(
            listOf(
                "Show menu" to { showMenu(true) },
                "Diagnostics" to { act("diagnostics") },
                "Register" to { act("register") },
                "Register (2 min)" to { act("register-2min") },
                "Check state" to { act("state") },
                "Time" to { act("time") },
                "Delete key" to { act("delete-key") },
                "Resolution test" to { startActivity(Intent(this, ResolutionActivity::class.java)) },
            ),
            listOf(
                "Stream on/off" to { act(if (Net.store.streamOn) "stream-off" else "stream-on") },
                "Overlay settings" to { log("Display over other apps: ${openSettings(this, ACTION_OVERLAY)}") },
                "Install settings" to { log("Install unknown apps: ${openSettings(this, ACTION_INSTALL)}") },
                "TV launcher" to { Launcher.tvLauncherIntent(this)?.let { startActivity(it); log("Opened the TV's own launcher") } ?: log("No other home app found") },
                "Home settings" to { log("Home app settings: ${openSettings(this, Settings.ACTION_HOME_SETTINGS)}") },
                "Developer options" to { log("Developer options: ${openSettings(this, Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS)}") },
                "Send report" to { act("report") },
                "Clear log" to { act("clear-log") },
            ),
        )
        val root = LinearLayout(this).apply { orientation = LinearLayout.VERTICAL }
        root.addView(status)
        for (row in buttons) {
            val line = LinearLayout(this).apply { orientation = LinearLayout.HORIZONTAL; setPadding(pad, 0, pad, 0) }
            for ((label, action) in row) {
                line.addView(
                    Button(this).apply { text = label; isAllCaps = false; setOnClickListener { action() } },
                    LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f),
                )
            }
            root.addView(line)
        }
        root.addView(scroll, LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f))
        return root
    }

    // --- Log and status ---------------------------------------------------------------------------

    /** Any thread. */
    private fun log(message: String) = AppLog.write(applicationContext, message)

    /** Main thread: a line just written to the log; the log view is only updated while it can be seen. */
    private fun show(line: String) {
        logText.append(line)
        if (logText.length > LOG_SHOWN * 4 / 3) logText.delete(0, logText.length - LOG_SHOWN)
        if (menuShown) return
        logView.text = logText
        scroll.post { scroll.scrollTo(0, logView.bottom) }
    }

    private fun tick() {
        val key = when {
            TvKeys.issuedCertificate() != null -> "registered, code ${TvKeys.code()}"
            TvKeys.hasKey() -> "key only, code ${TvKeys.code()}"
            else -> "no key"
        }
        val update = if (Update.confirmationPending) "\nUPDATE WAITING: show the menu and press OK" else ""
        status.text = "Server time ${Date(Net.store.serverTime)} · TV: $key · version ${BuildConfig.VERSION_CODE}$update\n" +
            (MenuService.instance?.summary() ?: "service NOT running")
        menu.showUpdateNote(Update.confirmationPending)
        main.postDelayed(::tick, 1000)
    }

    /** A button: runs the action in the service, off the main thread, and logs its result. */
    private fun act(name: String) {
        thread { log(MenuService.instance?.runAction(name) ?: "$name: the service isn't running") }
    }
}
