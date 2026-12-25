package app.laptopunlock

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ProtocolTest {
    @Test fun parsesPairingCode() {
        val fp = "ab".repeat(32)
        // Same shape as Go's url.Values.Encode: "+" for spaces, %2C for commas.
        val c = PairCode.parse("laptopunlock://pair?fp=$fp&h=192.168.1.5%2C10.0.0.2&n=My+Laptop&p=47800&s=a-b_c&v=1")!!
        assertEquals(PairCode(fp, "a-b_c", "My Laptop", 47800, listOf("192.168.1.5", "10.0.0.2")), c)
        for (bad in listOf("", "https://x.com", "laptopunlock://pair?v=1", "laptopunlock://pair", c.toString())) assertNull(PairCode.parse(bad))
    }

    @Test fun tellsSitesFromPrograms() {
        for (s in listOf("chatgpt.com", "https://chatgpt.com", "mail.google.com/mail/u/0", "localhost:3000", "example.com/report.pdf")) assertEquals(s, "url", targetKind(s))
        for (s in listOf("notepad", "chrome.exe", "C:\\Work\\plan.xlsx", "plan.docx", "ms-settings:display")) assertEquals(s, "app", targetKind(s))
    }

    @Test fun signsWhatTheLaptopChecks() {
        assertEquals("laptop-unlock/v1\nN\n{}", signedMessage("N", "{}".toByteArray()).decodeToString())
    }

    @Test fun understandsSpeech() {
        fun open(vararg w: String) = listOf(Step.Open(w.toList()))
        val cases = mapOf(
            "Open file manager" to open("file manager"),
            "open Chrome and YouTube" to open("Chrome", "YouTube"),
            "please open the camera." to open("camera"),
            "chrome kholo" to open("chrome"),
            "Calculator" to open("Calculator"),
            "search for cheap flights to Delhi" to open("https://www.google.com/search?q=cheap+flights+to+Delhi"),
            "play Arijit Singh songs on YouTube" to open("https://www.youtube.com/results?search_query=Arijit+Singh+songs"),
            "Close camera" to listOf(Step.Close(listOf("camera"))),
            "close the camera." to listOf(Step.Close(listOf("camera"))),
            "clothes camera" to listOf(Step.Close(listOf("camera"))),
            "close Notepad and Chrome" to listOf(Step.Close(listOf("Notepad", "Chrome"))),
            "camera band karo" to listOf(Step.Close(listOf("camera"))),
            "close camera and open notepad" to listOf(Step.Close(listOf("camera")), Step.Open(listOf("notepad"))),
            "open camera and then close it" to listOf(Step.Open(listOf("camera")), Step.Key("closewindow")),
            "close" to listOf(Step.Key("closewindow")),
            "close tab" to listOf(Step.Key("closetab")),
            "stop music" to listOf(Step.Key("playpause")),
            "Volume up" to listOf(Step.Key("volup", 5)),
            "lock my laptop" to listOf(Step.Power("lock")),
            "Shut down" to listOf(Step.Power("shutdown")),
            "unlock laptop" to listOf(Step.Unlock),
            "run morning routine" to listOf(Step.Routine("morning")),
            "Open notepad and type hello and open the door" to listOf(Step.Open(listOf("notepad")), Step.Type("hello and open the door")),
            "open notepad then press enter" to listOf(Step.Open(listOf("notepad")), Step.Key("enter")),
        )
        for ((said, want) in cases) assertEquals(said, want, understand(said))
        for (s in listOf("", "what is the weather like today")) assertNull(s, understand(s))
    }

    @Test fun sendsOnlyRealSentencesToTheAI() {
        for (s in listOf("open file manager", "open chrome and youtube", "close camera", "close file manager", "open notepad and type hello", "search for train times", "volume up", "play old songs on youtube"))
            assertTrue(s, simple(s, understand(s)!!))
        for (s in listOf("search for train times and write them in notepad", "open whatsapp and send message to Rahul", "write a letter to my boss",
            "open the email from my bank yesterday", "close everything except the browser", "search for shoes and open the first one")) assertFalse(s, understand(s)?.let { simple(s, it) } ?: false)
        assertEquals(listOf(true, false, null, null), listOf("Yes.", "nahi", "yes but change the name", "maybe").map { yesOrNo(it) })
    }
}
