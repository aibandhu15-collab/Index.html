package app.laptopunlock

import android.annotation.SuppressLint
import android.os.Bundle
import android.view.MotionEvent
import android.view.ViewConfiguration
import android.view.inputmethod.EditorInfo
import androidx.lifecycle.lifecycleScope
import app.laptopunlock.databinding.ActivityTouchpadBinding
import com.google.android.material.button.MaterialButton
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.launch
import org.json.JSONObject
import kotlin.math.abs
import kotlin.math.hypot

class TouchpadActivity : BaseActivity() {
    private val events = Channel<JSONObject>(100)
    private val moved = Channel<Unit>(Channel.CONFLATED)
    private var dx = 0f
    private var dy = 0f
    private var scroll = 0f

    @SuppressLint("ClickableViewAccessibility")
    override fun onCreate(state: Bundle?) {
        super.onCreate(state)
        val ui = ActivityTouchpadBinding.inflate(layoutInflater)
        setContentView(ui.root)
        supportActionBar?.setDisplayHomeAsUpEnabled(true)

        for ((label, key) in listOf("Enter" to "enter", "\u232B" to "backspace", "Esc" to "escape", "Tab" to "tab", "\u2190" to "left",
            "\u2191" to "up", "\u2193" to "down", "\u2192" to "right", "Win" to "win", "Alt+Tab" to "alttab", "Copy" to "copy", "Paste" to "paste",
            "Vol \u2212" to "voldown", "Vol +" to "volup", "Mute" to "mute", "Play/Pause" to "playpause", "Close window" to "closewindow")) {
            ui.keys.addView(MaterialButton(this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = label
                setOnClickListener { events.trySend(JSONObject().put("key", key)) }
            })
        }
        fun send() {
            val t = ui.text.text.toString()
            if (t.isNotEmpty() && events.trySend(JSONObject().put("text", t)).isSuccess) ui.text.text = null
        }
        ui.send.setOnClickListener { send() }
        ui.text.setOnEditorActionListener { _, id, _ -> (id == EditorInfo.IME_ACTION_SEND).also { if (it) send() } }

        var lastX = 0f
        var lastY = 0f
        var travelled = 0f
        var fingers = 0
        val slop = ViewConfiguration.get(this).scaledTouchSlop
        ui.pad.setOnTouchListener { _, e ->
            when (e.actionMasked) {
                MotionEvent.ACTION_DOWN -> { lastX = e.x; lastY = e.y; travelled = 0f; fingers = 1 }
                MotionEvent.ACTION_POINTER_DOWN -> { lastX = e.x; lastY = e.y; fingers = 2 }
                MotionEvent.ACTION_MOVE -> {
                    val x = e.x - lastX
                    val y = e.y - lastY
                    lastX = e.x
                    lastY = e.y
                    travelled += hypot(x, y)
                    if (fingers > 1) scroll += y * 2 else { dx += x * 1.2f; dy += y * 1.2f }
                    if (travelled > slop) moved.trySend(Unit)
                }
                MotionEvent.ACTION_UP -> if (travelled <= slop) {
                    dx = 0f; dy = 0f; scroll = 0f
                    val held = e.eventTime - e.downTime > ViewConfiguration.getLongPressTimeout()
                    events.trySend(JSONObject().put("click", if (held || fingers > 1) "right" else "left"))
                }
            }
            true
        }
        // Movement is merged while a request is on its way, so the pointer never lags behind.
        lifecycleScope.launch {
            for (u in moved) {
                val x = dx.toInt(); val y = dy.toInt(); val s = scroll.toInt()
                dx -= x; dy -= y; scroll -= s
                if (abs(x) + abs(y) + abs(s) > 0) deliver(JSONObject().put("dx", x).put("dy", y).put("scroll", s))
            }
        }
        lifecycleScope.launch { for (e in events) deliver(e) }
    }

    override fun onStart() {
        super.onStart()
        act { if (!gate()) finish() } // coming back after a while asks again
    }

    private suspend fun deliver(input: JSONObject) {
        try {
            laptop.command("input", JSONObject().put("input", input))
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            say(e.message ?: "Not sent")
        }
    }
}
