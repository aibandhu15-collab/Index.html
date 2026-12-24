package app.laptopunlock

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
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
}
