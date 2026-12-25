package app.laptopunlock

import android.app.Activity
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Canvas
import android.net.ConnectivityManager
import android.os.Looper
import android.security.keystore.KeyGenParameterSpec
import android.view.View
import android.widget.TextView
import kotlinx.coroutines.runBlocking
import org.json.JSONArray
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.io.File
import java.io.InputStream
import java.io.OutputStream
import java.security.Key
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyPairGeneratorSpi
import java.security.KeyStoreSpi
import java.security.Provider
import java.security.SecureRandom
import java.security.Security
import java.security.cert.Certificate
import java.security.spec.AlgorithmParameterSpec
import java.security.spec.ECGenParameterSpec
import java.util.Collections
import java.util.Date

/** Runs the real app against the real laptop server (laptop/cmd/devserver). */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "w411dp-h891dp-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class AppTest {
    private var server: Process? = null

    @Before fun fakeKeystore() {
        FakeKeys.keys.clear()
        // The JVM lacks Android's per-network DNS, so use the default route, as with a hotspot.
        shadowOf(RuntimeEnvironment.getApplication().getSystemService(ConnectivityManager::class.java)).clearAllNetworks()
        if (Security.getProvider("AndroidKeyStore") == null) Security.addProvider(FakeKeys())
    }

    @After fun stop() { server?.destroy() }

    private fun start(vararg args: String): PairCode {
        val exe = System.getenv("DEVSERVER")
        assumeTrue("DEVSERVER not set", exe != null)
        server = ProcessBuilder(exe, *args).redirectError(ProcessBuilder.Redirect.INHERIT).start()
        return PairCode.parse(server!!.inputStream.bufferedReader().readLine())!!
    }

    private fun shot(a: Activity, name: String) {
        val v = a.window.decorView
        v.measure(View.MeasureSpec.makeMeasureSpec(822, View.MeasureSpec.EXACTLY), View.MeasureSpec.makeMeasureSpec(1782, View.MeasureSpec.EXACTLY))
        v.layout(0, 0, 822, 1782)
        val b = Bitmap.createBitmap(822, 1782, Bitmap.Config.ARGB_8888)
        v.draw(Canvas(b))
        System.getenv("SHOTS")?.let { d -> File(d, "$name.png").outputStream().use { b.compress(Bitmap.CompressFormat.PNG, 90, it) } }
    }

    private fun waitFor(what: String, ok: () -> Boolean) {
        val end = System.currentTimeMillis() + 15000
        while (!ok()) {
            assertTrue("timed out: $what", System.currentTimeMillis() < end)
            shadowOf(Looper.getMainLooper()).idleFor(java.time.Duration.ofMillis(50)) // the clock only moves when told to
            Thread.sleep(20)
        }
    }

    @Test fun pairsUnlocksAndSavesRoutine() {
        val code = start()
        val laptop = Laptop.get(RuntimeEnvironment.getApplication())
        laptop.forget()
        val first = Robolectric.buildActivity(MainActivity::class.java).setup()
        shot(first.get(), "1-pairing")
        first.pause().stop().destroy()

        runBlocking {
            assertTrue(runCatching { laptop.pair(code.copy(fingerprint = "0".repeat(64))) }.exceptionOrNull() is NotReachable) // impostor laptop
            laptop.pair(code)
            assertTrue(laptop.status().getBoolean("locked"))
            val refused = runCatching { laptop.command("unlock") }.exceptionOrNull()
            assertEquals("this needs your fingerprint", refused?.message)
            assertTrue(laptop.status().getBoolean("locked"))
            laptop.command("unlock", approval = Keys.signer(Keys.UNLOCK))
            assertFalse(laptop.status().getBoolean("locked"))
            val r = JSONObject("""{"id":"","name":"Morning","enabled":true,"trigger":"time","time":"07:30","days":[1,2,3,4,5],
                "targets":[{"kind":"url","value":"chatgpt.com"}],"freshBrowser":false,"keepAwakeMin":60}""")
            laptop.command("routine.save", JSONObject().put("routine", r), Keys.signer(Keys.UNLOCK))
            laptop.command("input", JSONObject().put("input", JSONObject().put("dx", 5).put("text", "h\u00e9")))
        }
        val saved = runBlocking { JSONArray(laptop.command("routine.list")) }.getJSONObject(0)
        assertEquals("https://chatgpt.com", saved.getJSONArray("targets").getJSONObject(0).getString("value"))

        val main = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        waitFor("home shows the laptop state") { main.findViewById<TextView>(R.id.state).text == "Unlocked" }
        waitFor("routine is listed") { main.findViewById<android.widget.LinearLayout>(R.id.routines).childCount == 1 }
        shot(main, "2-home")

        val edit = Robolectric.buildActivity(RoutineActivity::class.java, Intent().putExtra("routine", saved.toString())).setup().get()
        assertEquals("07:30", edit.findViewById<TextView>(R.id.time).text.toString())
        shot(edit, "3-routine")
        shot(Robolectric.buildActivity(TouchpadActivity::class.java).setup().get(), "4-touchpad")

        runBlocking {
            laptop.command("close", JSONObject().put("text", "camera"))
            assertEquals("not open", runCatching { laptop.command("close", JSONObject().put("text", "excel")) }.exceptionOrNull()?.message)
        }
        val task = Robolectric.buildActivity(TaskActivity::class.java).setup().get()
        fun text(id: Int) = task.findViewById<TextView>(id).text.toString()
        runBlocking { laptop.command("task.start", JSONObject().put("text", "email Asha that I am late")) }
        waitFor("the AI asks") { text(R.id.question) == "Send the email to Asha?" && task.findViewById<View>(R.id.yes).isShown }
        shot(task, "5-ask")
        // As if the 30 minutes had just started; the JVM has no fingerprint sensor.
        BaseActivity::class.java.getDeclaredField("gateOpenUntil").apply { isAccessible = true }.setLong(null, Long.MAX_VALUE)
        task.findViewById<View>(R.id.yes).performClick()
        waitFor("the AI finishes") { text(R.id.result) == "Sent the email to Asha." }
        assertFalse(task.findViewById<View>(R.id.stop).isShown)
        shot(task, "6-done")

        server!!.destroy()
        server!!.waitFor()
        assertTrue(runBlocking { runCatching { laptop.status() } }.exceptionOrNull() is NotReachable)
    }

    @Test fun faceUnlockWorksOnlyWhenTheLaptopAllowsIt() {
        val laptop = Laptop.get(RuntimeEnvironment.getApplication())
        laptop.forget()
        val code = start("face")
        runBlocking {
            laptop.pair(code)
            assertTrue(laptop.allowFace)
            laptop.command("unlock")
            assertFalse(laptop.status().getBoolean("locked"))
        }
    }
}

/** Stands in for the phone's secure hardware, which the JVM does not have. */
class FakeKeys : Provider("AndroidKeyStore", 1.0, "test") {
    init {
        put("KeyStore.AndroidKeyStore", Store::class.java.name)
        put("KeyPairGenerator.EC", Gen::class.java.name)
    }

    companion object { val keys = HashMap<String, KeyPair>() }

    class Gen : KeyPairGeneratorSpi() {
        private lateinit var alias: String
        override fun initialize(size: Int, r: SecureRandom?) = throw UnsupportedOperationException()
        override fun initialize(p: AlgorithmParameterSpec, r: SecureRandom?) { alias = (p as KeyGenParameterSpec).keystoreAlias }
        override fun generateKeyPair(): KeyPair = KeyPairGenerator.getInstance("EC").run {
            initialize(ECGenParameterSpec("secp256r1"))
            generateKeyPair().also { keys[alias] = it }
        }
    }

    class Store : KeyStoreSpi() {
        override fun engineGetKey(a: String, p: CharArray?): Key? = keys[a]?.private
        override fun engineDeleteEntry(a: String) { keys.remove(a) }
        override fun engineLoad(s: InputStream?, p: CharArray?) {}
        override fun engineGetCertificateChain(a: String?): Array<Certificate>? = null
        override fun engineGetCertificate(a: String?): Certificate? = null
        override fun engineGetCreationDate(a: String?): Date? = null
        override fun engineSetKeyEntry(a: String?, k: Key?, p: CharArray?, c: Array<Certificate>?) {}
        override fun engineSetKeyEntry(a: String?, k: ByteArray?, c: Array<Certificate>?) {}
        override fun engineSetCertificateEntry(a: String?, c: Certificate?) {}
        override fun engineAliases() = Collections.enumeration(keys.keys)
        override fun engineContainsAlias(a: String) = a in keys
        override fun engineSize() = keys.size
        override fun engineIsKeyEntry(a: String) = a in keys
        override fun engineIsCertificateEntry(a: String?) = false
        override fun engineGetCertificateAlias(c: Certificate?): String? = null
        override fun engineStore(s: OutputStream?, p: CharArray?) {}
    }
}
