package app.laptopunlock

import android.os.Build
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.PrivateKey
import java.security.Signature
import java.security.spec.ECGenParameterSpec

/**
 * Two keys, both held by the phone's secure hardware and impossible to export:
 * DEVICE identifies this phone; UNLOCK only works right after a strong
 * biometric check, enforced by the hardware rather than by this app.
 */
object Keys {
    const val DEVICE = "device"
    const val UNLOCK = "unlock"
    private val store get() = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }

    /** Creates a fresh key and returns its public half. */
    fun create(alias: String): ByteArray {
        val spec = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
            .setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1"))
            .setDigests(KeyProperties.DIGEST_SHA256)
        if (alias == UNLOCK) {
            spec.setUserAuthenticationRequired(true).setInvalidatedByBiometricEnrollment(true)
            // Before Android 11 the default already is "strong biometric, every use".
            if (Build.VERSION.SDK_INT >= 30) spec.setUserAuthenticationParameters(0, KeyProperties.AUTH_BIOMETRIC_STRONG)
        }
        val g = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, "AndroidKeyStore")
        g.initialize(spec.build())
        return g.generateKeyPair().public.encoded
    }

    fun signer(alias: String): Signature =
        Signature.getInstance("SHA256withECDSA").apply { initSign(store.getKey(alias, null) as PrivateKey) }

    fun deleteAll() = listOf(DEVICE, UNLOCK).forEach { store.deleteEntry(it) }
}
