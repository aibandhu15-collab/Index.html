package app.laptopunlock

import android.os.Bundle
import android.text.format.DateFormat
import androidx.core.view.isVisible
import app.laptopunlock.databinding.ActivityRoutineBinding
import com.google.android.material.chip.Chip
import com.google.android.material.dialog.MaterialAlertDialogBuilder
import com.google.android.material.timepicker.MaterialTimePicker
import com.google.android.material.timepicker.TimeFormat
import org.json.JSONArray
import org.json.JSONObject

class RoutineActivity : BaseActivity() {
    private lateinit var ui: ActivityRoutineBinding
    private var time = "07:30"

    override fun onCreate(state: Bundle?) {
        super.onCreate(state)
        ui = ActivityRoutineBinding.inflate(layoutInflater)
        setContentView(ui.root)
        supportActionBar?.setDisplayHomeAsUpEnabled(true)
        val saved = intent.getStringExtra("routine")?.let { JSONObject(it) }
        val id = saved?.getString("id") ?: ""

        val days = saved?.optJSONArray("days")?.let { a -> List(a.length()) { a.getInt(it) } } ?: (1..5).toList()
        val chips = MainActivity.DAYS.mapIndexed { i, d ->
            Chip(this, null, com.google.android.material.R.attr.chipStyle).apply {
                text = d
                isCheckable = true
                isChecked = i in days
                ui.days.addView(this)
            }
        }
        ui.name.setText(saved?.getString("name") ?: "Morning")
        ui.enabled.isChecked = saved?.getBoolean("enabled") ?: true
        time = state?.getString("time") ?: saved?.getString("time")?.ifEmpty { null } ?: time
        ui.time.text = time
        ui.trigger.setOnCheckedChangeListener { _, c -> ui.`when`.isVisible = c == R.id.atTime }
        ui.trigger.check(if (saved?.getString("trigger") == "signin") R.id.atSignIn else R.id.atTime)
        ui.targets.setText(saved?.getJSONArray("targets")?.let { a -> List(a.length()) { a.getJSONObject(it).getString("value") }.joinToString("\n") } ?: "https://chatgpt.com")
        ui.fresh.isChecked = saved?.getBoolean("freshBrowser") ?: false
        ui.awake.addOnChangeListener { _, v, _ -> ui.awakeLabel.text = "Stay awake for ${v.toInt()} minutes afterwards" }
        ui.awakeLabel.text = "Stay awake for 0 minutes afterwards"
        ui.awake.value = ((saved?.getInt("keepAwakeMin") ?: 60) / 15 * 15).toFloat()

        ui.time.setOnClickListener {
            val (h, m) = time.split(":").map { it.toInt() }
            MaterialTimePicker.Builder().setHour(h).setMinute(m)
                .setTimeFormat(if (DateFormat.is24HourFormat(this)) TimeFormat.CLOCK_24H else TimeFormat.CLOCK_12H).build().apply {
                    addOnPositiveButtonClickListener {
                        time = "%02d:%02d".format(java.util.Locale.ROOT, hour, minute)
                        ui.time.text = time
                    }
                }.show(supportFragmentManager, "time")
        }
        ui.run.isVisible = saved != null
        ui.delete.isVisible = saved != null
        ui.save.setOnClickListener {
            act {
                val targets = JSONArray()
                ui.targets.text.toString().lines().map { it.trim() }.filter { it.isNotEmpty() }
                    .forEach { targets.put(JSONObject().put("kind", targetKind(it)).put("value", it)) }
                val r = JSONObject().put("id", id).put("name", ui.name.text.toString()).put("enabled", ui.enabled.isChecked)
                    .put("trigger", if (ui.atSignIn.isChecked) "signin" else "time").put("time", time)
                    .put("days", JSONArray(chips.indices.filter { chips[it].isChecked })).put("targets", targets)
                    .put("freshBrowser", ui.fresh.isChecked).put("keepAwakeMin", ui.awake.value.toInt())
                if (approved("Save routine", "routine.save", JSONObject().put("routine", r))) finish()
            }
        }
        ui.run.setOnClickListener { act { if (approved("Run routine", "routine.run", JSONObject().put("id", id))) say("Running on the laptop") } }
        ui.delete.setOnClickListener {
            MaterialAlertDialogBuilder(this).setMessage("Delete this routine?").setNegativeButton("Cancel", null)
                .setPositiveButton("Delete") { _, _ ->
                    act {
                        if (gate()) {
                            laptop.command("routine.delete", JSONObject().put("id", id))
                            finish()
                        }
                    }
                }.show()
        }
    }

    override fun onSaveInstanceState(out: Bundle) {
        super.onSaveInstanceState(out)
        out.putString("time", time)
    }
}
