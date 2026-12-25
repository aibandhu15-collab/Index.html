package app.laptopunlock

import android.os.Bundle
import android.view.WindowManager
import android.view.inputmethod.EditorInfo
import androidx.core.view.isVisible
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import androidx.lifecycle.withResumed
import app.laptopunlock.databinding.ActivityTaskBinding
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONObject

/** Shows what the AI assistant is doing on the laptop, and answers its questions. */
class TaskActivity : BaseActivity() {
    private lateinit var ui: ActivityTaskBinding
    private var now = JSONObject()
    private var sending = false

    override fun onCreate(state: Bundle?) {
        super.onCreate(state)
        ui = ActivityTaskBinding.inflate(layoutInflater)
        setContentView(ui.root)
        supportActionBar?.setDisplayHomeAsUpEnabled(true)
        ui.stop.setOnClickListener { stop() }
        ui.yes.setOnClickListener { answer("yes") }
        ui.no.setOnClickListener { answer("no") }
        ui.speak.setOnClickListener { listen(if (question().isEmpty()) "Tell the laptop what to do" else question()) }
        ui.box.setEndIconOnClickListener { typed() }
        ui.text.setOnEditorActionListener { _, id, _ -> (id == EditorInfo.IME_ACTION_GO).also { if (it) typed() } }
        if (state == null) intent.getStringExtra("task")?.let { start(it) }
        lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.STARTED) {
                while (true) {
                    try {
                        if (!sending) show(JSONObject(laptop.command("task.status")))
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        ui.state.text = "Can't reach the laptop. It may still be working. To stop it there, press Windows+L."
                    }
                    delay(1000)
                }
            }
        }
    }

    private fun question() = now.optString("question")
    private fun running() = now.optBoolean("running")

    private fun typed() {
        val t = ui.text.text.toString().trim()
        if (t.isEmpty()) return
        ui.text.text = null
        if (question().isNotEmpty()) answer(t) else start(t)
    }

    override fun heard(text: String) {
        val q = question()
        when {
            q.isNotEmpty() && now.optBoolean("yesNo") -> when (yesOrNo(text)) {
                true -> answer("yes")
                false -> answer("no")
                null -> say("I heard \u201C$text\u201D. Tap Yes or No.")
            }
            q.isNotEmpty() -> answer(text)
            running() && text.trim().lowercase() in setOf("stop", "cancel", "ruko", "band karo") -> stop()
            running() -> say("It is still working. Stop it first.")
            else -> start(text)
        }
    }

    private fun start(task: String) = act {
        lifecycle.withResumed {}
        if (!gate()) return@act
        sending = true
        try {
            show(JSONObject(laptop.command("task.start", JSONObject().put("text", task))))
        } finally {
            sending = false
        }
    }

    private fun stop() = act { laptop.command("task.stop") }

    /** The question goes along, so an answer can never count for a different one. */
    private fun answer(text: String) {
        val args = JSONObject().put("task", now.optInt("id")).put("question", question()).put("text", text)
        ui.ask.isVisible = false
        act { if (gate()) laptop.command("task.answer", args) }
    }

    private fun show(s: JSONObject) {
        now = s
        val q = question()
        val steps = s.getJSONArray("steps").strings()
        ui.task.text = s.getString("task")
        ui.steps.text = steps.takeLast(12).joinToString("\n") { "\u2022 $it" }
        ui.state.text = when {
            q.isNotEmpty() -> "Waiting for you"
            running() -> "Working\u2026"
            s.getInt("id") == 0 -> "Say or type what the laptop should do."
            s.getBoolean("failed") -> "Not finished"
            else -> "Done"
        }
        ui.progress.isVisible = running() && q.isEmpty()
        ui.result.text = s.getString("result")
        ui.result.isVisible = s.getString("result").isNotEmpty()
        ui.cost.text = "About $%.2f so far".format(java.util.Locale.US, s.getDouble("cost"))
        ui.cost.isVisible = s.getDouble("cost") > 0
        ui.ask.isVisible = q.isNotEmpty()
        ui.question.text = q
        ui.yesNo.isVisible = s.getBoolean("yesNo")
        ui.stop.isVisible = running()
        ui.speak.isEnabled = !running() || q.isNotEmpty()
        ui.box.isEnabled = !running() || q.isNotEmpty() && !s.getBoolean("yesNo")
        ui.box.hint = if (q.isNotEmpty()) "Your answer" else "What should the laptop do?"
        // Keep Stop within reach while it works.
        if (running()) window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON) else window.clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
    }
}
