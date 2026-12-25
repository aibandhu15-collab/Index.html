package app.laptopunlock

import java.net.URLEncoder

/** One thing to do on the laptop, understood from speech. */
sealed interface Step {
    data class Open(val what: List<String>) : Step
    data class Close(val what: List<String>) : Step
    data class Power(val action: String) : Step
    data class Key(val key: String, val times: Int = 1) : Step
    data class Type(val text: String) : Step
    data class Scroll(val amount: Int) : Step
    data class Routine(val name: String) : Step
    data object Unlock : Step
}

private val keys = mapOf(
    "volume up|increase volume|increase the volume|louder|volume badhao" to Step.Key("volup", 5),
    "volume down|decrease volume|decrease the volume|quieter|volume kam karo" to Step.Key("voldown", 5),
    "mute|unmute|mute volume" to Step.Key("mute"),
    "pause|play|resume|play music|pause music|stop music|pause video|play video" to Step.Key("playpause"),
    "next|next song|next track|next video" to Step.Key("next"),
    "previous|previous song|previous track|previous video" to Step.Key("prev"),
    "enter|press enter|new line" to Step.Key("enter"),
    "escape|press escape" to Step.Key("escape"),
    "backspace|press backspace" to Step.Key("backspace"),
    "tab|press tab" to Step.Key("tab"),
    "copy|copy this" to Step.Key("copy"),
    "paste|paste this" to Step.Key("paste"),
    "close|close it|close that|close this app|close the app|close window|close this|close the window|close this window|band karo" to Step.Key("closewindow"),
    "switch window|next window|change window" to Step.Key("alttab"),
    "start menu|open start menu" to Step.Key("win"),
    "show desktop|minimize everything|minimise everything" to Step.Key("showdesktop"),
    "screenshot|take screenshot|take a screenshot" to Step.Key("screenshot"),
    "new tab|open new tab|open a new tab" to Step.Key("newtab"),
    "close tab|close this tab|close the tab" to Step.Key("closetab"),
    "refresh|reload|refresh page|refresh the page" to Step.Key("refresh"),
    "scroll down|page down" to Step.Scroll(-600),
    "scroll up|page up" to Step.Scroll(600),
    "unlock|unlock laptop|unlock my laptop|unlock the laptop|unlock computer" to Step.Unlock,
    "lock|lock laptop|lock my laptop|lock the laptop|lock computer" to Step.Power("lock"),
    "sleep|go to sleep|sleep laptop|laptop sleep" to Step.Power("sleep"),
    "restart|reboot|restart laptop|restart my laptop|restart the laptop" to Step.Power("restart"),
    "shutdown|shut down|shut down laptop|shut down my laptop|shut down the laptop|shutdown laptop|turn off laptop|turn off the laptop" to Step.Power("shutdown"),
).flatMap { (names, step) -> names.split("|").map { it to step } }.toMap()

private const val VERBS = "open|start|launch|type|write|search|google|play|pause|press|closed?|exit|quit|lock|unlock|scroll|run|mute|volume|take|copy|paste|refresh"
private val next = Regex("""\s*(?:,|\band then\b|\bthen\b|\band\b)\s*(?=(?:$VERBS)\b)""", RegexOption.IGNORE_CASE)
private fun rx(p: String) = Regex(p, RegexOption.IGNORE_CASE)
private val typing = rx("""^(?:type|write)\s+(.+)$""")
private val youtube = listOf(rx("""^(?:search|play|find)\s+(?:for\s+)?(.+?)\s+(?:on|in)\s+you\s?tube$"""), rx("""^search\s+you\s?tube\s+for\s+(.+)$"""))
private val web = rx("""^(?:search|google)\s+(?:(?:on\s+)?google\s+)?(?:for\s+)?(.+?)(?:\s+on\s+google)?$""")
private val routine = listOf(rx("""^(?:run|start)\s+(?:the\s+|my\s+)?(.+?)\s+routine$"""), rx("""^run\s+(.+)$"""))
private val opening = listOf(rx("""^(?:open|start|launch)\s+(.+)$"""), rx("""^(.+?)\s+(?:kholo|khol do|chalu karo|open karo)$"""))

// "clothes" and "closed" are how speech recognition often hears "close".
private val closing = listOf(rx("""^(?:closed?|clothes|exit|quit|stop)\s+(.+)$"""), rx("""^(.+?)\s+(?:band karo|band kar do|close karo|close kar do)$"""))

private fun names(s: String) = s.split(rx("""\s*,\s*|\s+and\s+""")).map { it.replace(rx("^(?:the|my|a) "), "") }.filter { it.isNotBlank() }

private fun url(prefix: String, q: String) = Step.Open(listOf(prefix + URLEncoder.encode(q, "UTF-8")))

private fun step(s: String): Step? {
    keys[s.lowercase()]?.let { return it }
    typing.find(s)?.let { return Step.Type(it.groupValues[1]) }
    youtube.firstNotNullOfOrNull { it.find(s) }?.let { return url("https://www.youtube.com/results?search_query=", it.groupValues[1]) }
    web.find(s)?.let { return url("https://www.google.com/search?q=", it.groupValues[1]) }
    routine.firstNotNullOfOrNull { it.find(s) }?.let { return Step.Routine(it.groupValues[1]) }
    closing.firstNotNullOfOrNull { it.find(s) }?.let { return Step.Close(names(it.groupValues[1])) }
    opening.firstNotNullOfOrNull { it.find(s) }?.let { return Step.Open(names(it.groupValues[1])) }
    // A short name on its own, such as "calculator", means open it.
    return if (s.split(" ").size <= 2) Step.Open(listOf(s)) else null
}

/** Splits "open notepad and type hello" into steps; null if any part is not understood. */
fun understand(speech: String): List<Step>? {
    var rest = speech.trim().trimEnd('.', '?', '!').replace(rx("""^(?:please|hey laptop|ok laptop|laptop)[\s,]+"""), "").replace(rx("""\s+please$"""), "")
    if (rest.isEmpty()) return null
    val out = mutableListOf<Step>()
    while (true) {
        // Everything after "type" is text, even if it contains command words.
        val cut = if (typing.matches(rest)) null else next.find(rest, 1)
        out += step((if (cut == null) rest else rest.substring(0, cut.range.first)).trim()) ?: return null
        rest = rest.substring((cut ?: return out).range.last + 1)
    }
}

/**
 * Whether the quick commands surely cover what was said. Otherwise it goes to
 * the AI assistant, which is slower and costs money but understands sentences.
 */
fun simple(heard: String, steps: List<Step>): Boolean {
    if (Regex("""\b(?:write|reply|send|email)\b""", RegexOption.IGNORE_CASE).containsMatchIn(heard)) return false
    if (steps.any { s -> s is Step.Close && s.what.any { it.split(" ").size > 3 } }) return false
    return steps.filterIsInstance<Step.Open>().flatMap { it.what }.all { w ->
        if (w.startsWith("https://")) steps.size == 1 else w.split(" ").size <= 3
    }
}

/** A spoken yes or no; null if it was anything else. */
fun yesOrNo(heard: String): Boolean? = when (heard.trim().trimEnd('.', '!').lowercase()) {
    "yes", "yes please", "yeah", "haan", "haan ji", "ha", "ji haan" -> true
    "no", "nope", "no thanks", "nahi", "nahin", "mat karo", "stop", "cancel" -> false
    else -> null
}
