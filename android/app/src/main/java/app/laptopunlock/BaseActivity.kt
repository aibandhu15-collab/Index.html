package app.laptopunlock

import android.content.ActivityNotFoundException
import android.content.Intent
import android.os.SystemClock
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.speech.RecognizerIntent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_STRONG
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_WEAK
import androidx.biometric.BiometricPrompt
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import com.google.android.material.snackbar.Snackbar
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import org.json.JSONObject
import java.io.IOException
import java.security.Signature
import kotlin.coroutines.resume

abstract class BaseActivity : AppCompatActivity() {
    protected val laptop by lazy { Laptop.get(this) }
    protected var comingBack = false // from the speech screen

    private val speech = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { r ->
        comingBack = false
        r.data?.getStringArrayListExtra(RecognizerIntent.EXTRA_RESULTS)?.firstOrNull()?.let { heard(it) }
    }

    protected open fun heard(text: String) {}

    /** Opens the phone's own speech screen. Indian English also copes with Hindi words in Latin letters. */
    protected fun listen(hint: String) {
        comingBack = true
        val i = Intent(RecognizerIntent.ACTION_RECOGNIZE_SPEECH)
            .putExtra(RecognizerIntent.EXTRA_LANGUAGE_MODEL, RecognizerIntent.LANGUAGE_MODEL_FREE_FORM)
            .putExtra(RecognizerIntent.EXTRA_LANGUAGE, "en-IN")
            .putExtra(RecognizerIntent.EXTRA_PROMPT, hint)
        try {
            speech.launch(i)
        } catch (_: ActivityNotFoundException) {
            comingBack = false
            say("This phone has no speech recognition. Install or enable the Google app.")
        }
    }

    protected fun say(text: String) =
        Snackbar.make(findViewById(android.R.id.content), text, Snackbar.LENGTH_LONG).setTextMaxLines(5).show()

    /** Runs a task and shows its failure in words. */
    protected fun act(block: suspend () -> Unit): Job = lifecycleScope.launch {
        try {
            block()
        } catch (e: CancellationException) {
            throw e
        } catch (e: KeyPermanentlyInvalidatedException) {
            say("The fingerprints or faces on this phone changed, so the laptop no longer trusts it. Forget the laptop and pair again.")
        } catch (e: NotReachable) {
            say(e.message!!)
        } catch (e: LaptopError) {
            say(e.message!!)
        } catch (e: IOException) {
            say("The connection to the laptop dropped. Try again.")
        } catch (e: Exception) {
            say(e.message ?: e.javaClass.simpleName)
        }
    }

    /** null when the user cancelled. */
    private suspend fun prompt(title: String, level: Int, crypto: Signature?): BiometricPrompt.AuthenticationResult? =
        suspendCancellableCoroutine { k ->
            val p = BiometricPrompt(this, ContextCompat.getMainExecutor(this), object : BiometricPrompt.AuthenticationCallback() {
                override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) = k.resume(result)
                override fun onAuthenticationError(code: Int, message: CharSequence) {
                    if (code !in setOf(BiometricPrompt.ERROR_USER_CANCELED, BiometricPrompt.ERROR_NEGATIVE_BUTTON, BiometricPrompt.ERROR_CANCELED)) say(message.toString())
                    k.resume(null)
                }
            })
            val info = BiometricPrompt.PromptInfo.Builder().setTitle(title).setSubtitle(laptop.name)
                .setNegativeButtonText("Cancel").setAllowedAuthenticators(level).setConfirmationRequired(false).build()
            if (crypto != null) p.authenticate(info, BiometricPrompt.CryptoObject(crypto)) else p.authenticate(info)
            k.invokeOnCancellation { runOnUiThread { p.cancelAuthentication() } }
        }

    /** Sends a command that needs a fresh biometric check. False if cancelled. */
    protected suspend fun approved(title: String, action: String, args: JSONObject = JSONObject(), face: Boolean = laptop.preferFace): Boolean {
        val signature = if (face) {
            prompt(title, BIOMETRIC_WEAK, null) ?: return false
            null
        } else {
            val r = prompt(title, BIOMETRIC_STRONG, Keys.signer(Keys.UNLOCK)) ?: return false
            r.cryptoObject!!.signature!!
        }
        gateOpenUntil = SystemClock.elapsedRealtime() + GATE_MS
        laptop.command(action, args, signature)
        return true
    }

    /** Ordinary controls ask once, then stay open for half an hour of use. */
    protected suspend fun gate(): Boolean {
        if (SystemClock.elapsedRealtime() > gateOpenUntil && prompt("Control your laptop", BIOMETRIC_WEAK, null) == null) return false
        gateOpenUntil = SystemClock.elapsedRealtime() + GATE_MS
        return true
    }

    /**
     * Opens things and runs routines. While the laptop is unlocked the gate is
     * enough; if it is locked, the laptop itself insists on a fresh biometric.
     */
    protected suspend fun allowed(title: String, action: String, args: JSONObject): Boolean {
        if (!gate()) return false
        try {
            laptop.command(action, args)
        } catch (e: LaptopError) {
            if (e.code != 403) throw e
            return approved(title, action, args)
        }
        return true
    }

    companion object {
        private const val GATE_MS = 30 * 60_000L
        private var gateOpenUntil = 0L
    }
}
