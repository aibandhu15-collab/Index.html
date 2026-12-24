package app.laptopunlock

import java.net.URI
import java.net.URLDecoder

/** What the laptop's pairing QR code contains. */
data class PairCode(val fingerprint: String, val secret: String, val name: String, val port: Int, val hosts: List<String>) {
    companion object {
        fun parse(text: String): PairCode? = runCatching {
            val u = URI(text.trim())
            require(u.scheme == "laptopunlock" && u.host == "pair")
            val q = u.rawQuery.split("&").associate {
                val (k, v) = it.split("=", limit = 2)
                k to URLDecoder.decode(v, "UTF-8")
            }
            require(q["v"] == "1")
            val fp = q.getValue("fp")
            require(fp.matches(Regex("[0-9a-f]{64}")))
            PairCode(fp, q.getValue("s"), q.getValue("n"), q.getValue("p").toInt(),
                q.getValue("h").split(",").filter { it.isNotEmpty() })
        }.getOrNull()
    }
}

/** Must match SignedMessage in the laptop's core/server.go. */
fun signedMessage(nonce: String, body: ByteArray): ByteArray = "laptop-unlock/v1\n$nonce\n".toByteArray() + body

private val site = Regex("""[\w-]+(\.[\w-]+)+(:\d+)?([/?#].*)?""")
private val programFile = Regex(""".*\.(exe|bat|cmd|lnk|msc|ps1|txt|docx?|xlsx?|pptx?|pdf)""", RegexOption.IGNORE_CASE)

/** Guesses whether a typed line is a website ("url") or a program or file ("app"). */
fun targetKind(line: String): String = when {
    line.startsWith("http://", true) || line.startsWith("https://", true) -> "url"
    line.startsWith("localhost", true) -> "url"
    site.matches(line) && !(programFile.matches(line) && '/' !in line) -> "url"
    else -> "app"
}
