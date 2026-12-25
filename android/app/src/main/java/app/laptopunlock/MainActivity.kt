package app.laptopunlock

import android.content.Intent
import android.os.Bundle
import android.view.Menu
import android.view.MenuItem
import android.view.inputmethod.EditorInfo
import androidx.core.view.isVisible
import androidx.lifecycle.withResumed
import app.laptopunlock.databinding.ActivityMainBinding
import com.google.android.material.button.MaterialButton
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import androidx.lifecycle.lifecycleScope
import org.json.JSONArray
import org.json.JSONObject

class MainActivity : BaseActivity() {
    private lateinit var ui: ActivityMainBinding
    private var refresh: Job? = null
    private var offerUnlock = false
    private var busy = false
    private var ai = false

    private val scanner = registerForActivityResult(ScanContract()) { r ->
        val text = r.contents ?: return@registerForActivityResult
        val code = PairCode.parse(text)
        if (code == null) say("That is not a Laptop Unlock code.") else pair(code)
    }

    override fun onCreate(state: Bundle?) {
        super.onCreate(state)
        ui = ActivityMainBinding.inflate(layoutInflater)
        setContentView(ui.root)
        offerUnlock = state == null
        ui.scan.setOnClickListener {
            scanner.launch(ScanOptions().setDesiredBarcodeFormats(ScanOptions.QR_CODE).setBeepEnabled(false).setOrientationLocked(false)
                .setPrompt("Point at the code on the laptop"))
        }
        ui.unlock.setOnClickListener { unlock(false) }
        ui.unlockFace.setOnClickListener { unlock(true) }
        ui.wake.setOnClickListener { act { laptop.wake(); startRefresh() } }
        ui.lock.setOnClickListener { power("lock", "Locked") }
        ui.sleep.setOnClickListener { power("sleep", "Going to sleep") }
        ui.restart.setOnClickListener { confirm("Restart the laptop?", "Restart") { power("restart", "Restarting") } }
        ui.shutdown.setOnClickListener {
            confirm("Shut down the laptop? The phone cannot switch it back on, and routines will not run.", "Shut down") { power("shutdown", "Shutting down") }
        }
        ui.touchpad.setOnClickListener { act { if (gate()) startActivity(Intent(this, TouchpadActivity::class.java)) } }
        ui.voice.setOnClickListener { listen(if (ai) "Tell the laptop what to do" else "Say: open file manager") }
        ui.assistant.setOnClickListener { act { if (gate()) startActivity(Intent(this, TaskActivity::class.java)) } }
        ui.openBox.setEndIconOnClickListener { openNow() }
        ui.open.setOnEditorActionListener { _, id, _ -> (id == EditorInfo.IME_ACTION_GO).also { if (it) openNow() } }
        ui.addRoutine.setOnClickListener { startActivity(Intent(this, RoutineActivity::class.java)) }
    }

    override fun onStart() {
        super.onStart()
        show()
    }

    override fun onStop() {
        super.onStop()
        refresh?.cancel()
        offerUnlock = !isChangingConfigurations && !comingBack
        comingBack = false
    }

    override fun onCreateOptionsMenu(menu: Menu): Boolean {
        if (laptop.paired) menuInflater.inflate(R.menu.main, menu)
        return true
    }

    override fun onOptionsItemSelected(item: MenuItem): Boolean {
        if (item.itemId != R.id.forget) return super.onOptionsItemSelected(item)
        confirm("Forget ${laptop.name}? Also remove this phone in Laptop Unlock on the laptop.", "Forget") {
            laptop.forget()
            show()
        }
        return true
    }

    private fun confirm(text: String, yes: String, then: () -> Unit) {
        MaterialAlertDialogBuilder(this).setMessage(text).setNegativeButton("Cancel", null).setPositiveButton(yes) { _, _ -> then() }.show()
    }

    private fun show() {
        invalidateOptionsMenu()
        ui.pairing.isVisible = !laptop.paired
        ui.home.isVisible = laptop.paired
        refresh?.cancel()
        if (!laptop.paired) return
        ui.name.text = laptop.name
        ui.unlockFace.isVisible = laptop.allowFace
        setReachable(false, "Looking for the laptop\u2026")
        ui.wake.isVisible = false
        startRefresh()
    }

    private fun setReachable(on: Boolean, text: String) {
        ui.state.text = text
        ui.wake.isVisible = !on
        listOf(ui.unlock, ui.unlockFace, ui.lock, ui.sleep, ui.restart, ui.shutdown, ui.touchpad, ui.voice, ui.assistant, ui.openBox, ui.addRoutine).forEach { it.isEnabled = on }
    }

    private fun startRefresh() {
        refresh?.cancel()
        refresh = lifecycleScope.launch {
            while (true) {
                try {
                    update()
                } catch (e: CancellationException) {
                    throw e
                } catch (e: LaptopError) {
                    setReachable(false, e.message!!)
                } catch (_: Exception) {
                    setReachable(false, "Not found. It may be off, asleep, or on another network.")
                }
                delay(4000)
            }
        }
    }

    private suspend fun update() {
        val st = laptop.status()
        val locked = st.getBoolean("locked")
        setReachable(true, when {
            !st.getBoolean("passwordStored") -> "Connected, but the Windows password is not saved on the laptop yet"
            !st.getBoolean("signedIn") -> "Waiting for you to sign in"
            locked -> "Locked"
            else -> "Unlocked"
        })
        ai = st.optBoolean("ai") // missing on older laptop versions
        ui.assistant.isVisible = ai
        ui.unlock.isEnabled = locked
        ui.unlockFace.isEnabled = locked
        ui.unlockFace.isVisible = laptop.allowFace
        showRoutines(JSONArray(laptop.command("routine.list")))
        // Opening the app next to a locked laptop goes straight to the finger or face check.
        if (offerUnlock && locked && st.getBoolean("passwordStored") && !busy) unlock(laptop.preferFace)
        offerUnlock = false
    }

    private fun unlock(face: Boolean): Job? {
        if (busy) return null
        busy = true
        return act {
            try {
                laptop.preferFace = face
                if (approved("Unlock laptop", "unlock", face = face)) say("Unlocked")
                update()
            } finally {
                busy = false
            }
        }
    }

    private fun power(action: String, done: String) = act {
        if (gate()) {
            laptop.command(action)
            say(done)
        }
    }

    private fun openNow() = act {
        val line = ui.open.text.toString().trim()
        if (line.isEmpty()) return@act
        (understand(line)?.singleOrNull() as? Step.Close)?.let {
            if (close(it.what)) {
                ui.open.text = null
                say("Closed")
            }
            return@act
        }
        val t = targets(listOf(line))
        if (allowed("Open on laptop", "open", JSONObject().put("targets", t))) {
            ui.open.text = null
            say("Opened")
        }
    }

    private suspend fun close(what: List<String>): Boolean {
        for (w in what) try {
            if (!allowed("Close on laptop", "close", JSONObject().put("text", w))) return false
        } catch (e: LaptopError) {
            throw if (e.code == 400) LaptopError("Update Laptop Unlock on the laptop first. This version cannot close things by name.") else e
        }
        return true
    }

    private fun targets(what: List<String>) = JSONArray(what.map { JSONObject().put("kind", targetKind(it)).put("value", it) })

    override fun heard(text: String) {
        obey(text)
    }

    private suspend fun askAI(task: String) {
        if (gate()) startActivity(Intent(this, TaskActivity::class.java).putExtra("task", task))
    }

    private fun obey(heard: String) = act {
        lifecycle.withResumed {} // a fingerprint prompt cannot appear earlier
        val steps = understand(heard)
        if (ai && (steps == null || !simple(heard, steps))) return@act askAI(heard)
        if (steps == null) throw LaptopError("I heard \u201C$heard\u201D, but I don't know how to do that. The AI assistant could: switch it on in Laptop Unlock on the laptop.")
        say("\u201C$heard\u201D")
        for ((i, s) in steps.withIndex()) {
            if (i > 0) delay(if (steps[i - 1] is Step.Open) 2500 else 400) // let a window come up before typing into it
            when (s) {
                is Step.Unlock -> { unlock(laptop.preferFace)?.join() }
                is Step.Power -> when (s.action) {
                    "restart" -> ui.restart.performClick()
                    "shutdown" -> ui.shutdown.performClick()
                    else -> power(s.action, "Done").join()
                }
                is Step.Open -> try {
                    if (!allowed("Open on laptop", "open", JSONObject().put("targets", targets(s.what)))) return@act
                } catch (e: LaptopError) {
                    if (!ai || i > 0 || e.code != 422) throw e
                    return@act askAI(heard) // not a program after all
                }
                is Step.Close -> if (!close(s.what)) return@act
                is Step.Routine -> {
                    val all = JSONArray(laptop.command("routine.list"))
                    val r = (0 until all.length()).map { all.getJSONObject(it) }.firstOrNull { it.getString("name").equals(s.name, true) }
                        ?: throw LaptopError("There is no routine called \u201C${s.name}\u201D.")
                    if (!allowed("Run routine", "routine.run", JSONObject().put("id", r.getString("id")))) return@act
                }
                is Step.Key -> repeat(s.times) { if (!input(JSONObject().put("key", s.key))) return@act }
                is Step.Type -> if (!input(JSONObject().put("text", s.text))) return@act
                is Step.Scroll -> if (!input(JSONObject().put("scroll", s.amount))) return@act
            }
        }
    }

    private suspend fun input(i: JSONObject): Boolean {
        if (!gate()) return false
        laptop.command("input", JSONObject().put("input", i))
        return true
    }

    private var shown = ""

    private fun showRoutines(list: JSONArray) {
        if (list.toString() == shown) return
        shown = list.toString()
        ui.noRoutines.isVisible = list.length() == 0
        ui.routines.removeAllViews()
        for (i in 0 until list.length()) {
            val r = list.getJSONObject(i)
            val on = if (r.getBoolean("enabled")) "" else " (off)"
            val whenText = if (r.getString("trigger") == "signin") "After sign-in" else "${r.getString("time")}, ${dayText(r.getJSONArray("days"))}"
            ui.routines.addView(MaterialButton(this, null, com.google.android.material.R.attr.materialButtonOutlinedStyle).apply {
                text = "${r.getString("name")}$on\n$whenText"
                textAlignment = android.view.View.TEXT_ALIGNMENT_VIEW_START
                setOnClickListener { startActivity(Intent(this@MainActivity, RoutineActivity::class.java).putExtra("routine", r.toString())) }
            }, android.widget.LinearLayout.LayoutParams(-1, -2))
        }
    }

    private fun dayText(d: JSONArray): String {
        val s = List(d.length()) { d.getInt(it) }.toSet()
        return when (s) {
            (0..6).toSet() -> "every day"
            (1..5).toSet() -> "weekdays"
            else -> s.sorted().joinToString(" ") { DAYS[it] }
        }
    }

    private fun pair(code: PairCode) = act {
        say("Pairing with ${code.name}\u2026")
        try {
            laptop.pair(code)
        } catch (e: java.security.InvalidAlgorithmParameterException) {
            throw LaptopError("Add a fingerprint in this phone's settings first, then pair again.")
        }
        offerUnlock = false
        show()
        say("Paired with ${laptop.name}")
    }

    companion object {
        val DAYS = listOf("Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat")
    }
}
