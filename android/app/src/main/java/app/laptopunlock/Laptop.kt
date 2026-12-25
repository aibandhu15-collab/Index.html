package app.laptopunlock

import android.annotation.SuppressLint
import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Build
import android.util.Base64
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import org.json.JSONArray
import org.json.JSONObject
import java.io.IOException
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.InetAddress
import java.net.NetworkInterface
import java.net.SocketTimeoutException
import java.net.URL
import java.security.MessageDigest
import java.security.Signature
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import javax.net.ssl.HttpsURLConnection
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.X509TrustManager

/** The laptop answered and said no; the message is meant for the user. */
class LaptopError(message: String, val code: Int = 0) : Exception(message)
class NotReachable : IOException("Laptop not found. Is it on, and on the same Wi-Fi or this phone's hotspot?")

/** Talks to the paired laptop directly over the local network. */
class Laptop private constructor(private val context: Context) {
    private val prefs = context.getSharedPreferences("laptop", Context.MODE_PRIVATE)
    private val cm = context.getSystemService(ConnectivityManager::class.java)

    val paired get() = prefs.contains("device")
    val name get() = prefs.getString("name", "") ?: ""
    val allowFace get() = prefs.getBoolean("allowFace", false)
    var preferFace
        get() = allowFace && prefs.getBoolean("preferFace", false)
        set(v) = prefs.edit().putBoolean("preferFace", v).apply()

    private class Route(val host: String, val network: Network?)

    private var route: Route? = null
    private val searching = Mutex()
    private var pinned: Pair<String, SSLSocketFactory>? = null

    fun forget() {
        prefs.edit().clear().apply()
        Keys.deleteAll()
        route = null
    }

    // ---- secure connection ----

    /** Accepts exactly one certificate: the one whose fingerprint was in the QR code. */
    @SuppressLint("CustomX509TrustManager")
    private class Pin(private val fingerprint: String) : X509TrustManager {
        override fun checkClientTrusted(c: Array<X509Certificate>, a: String) = throw CertificateException()
        override fun checkServerTrusted(c: Array<X509Certificate>, a: String) {
            val got = MessageDigest.getInstance("SHA-256").digest(c[0].encoded).joinToString("") { "%02x".format(it) }
            if (got != fingerprint) throw CertificateException("not the paired laptop")
        }
        override fun getAcceptedIssuers() = emptyArray<X509Certificate>()
    }

    @Synchronized
    private fun socketFactory(fp: String): SSLSocketFactory {
        pinned?.let { if (it.first == fp) return it.second }
        val f = SSLContext.getInstance("TLS").apply { init(null, arrayOf(Pin(fp)), null) }.socketFactory
        pinned = fp to f
        return f
    }

    private fun http(r: Route, fp: String, port: Int, path: String, body: ByteArray?, headers: Map<String, String>, connectMs: Int): String {
        val url = URL("https://${r.host}:$port$path")
        val c = (r.network?.openConnection(url) ?: url.openConnection()) as HttpsURLConnection
        c.sslSocketFactory = socketFactory(fp)
        c.setHostnameVerifier { _, _ -> true } // identity is the pinned certificate, not a name
        c.connectTimeout = connectMs
        c.readTimeout = 45_000
        headers.forEach { (k, v) -> c.setRequestProperty(k, v) }
        if (body != null) {
            c.doOutput = true
            c.setFixedLengthStreamingMode(body.size)
            c.outputStream.use { it.write(body) }
        }
        val ok = c.responseCode == 200
        val text = (if (ok) c.inputStream else c.errorStream)?.use { it.readBytes().decodeToString() } ?: ""
        if (!ok) throw LaptopError(runCatching { JSONObject(text).getString("error") }.getOrDefault("Laptop error ${c.responseCode}"), c.responseCode)
        return text
    }

    // ---- finding the laptop ----

    /** Wi-Fi networks are named explicitly, because Android avoids Wi-Fi without internet. null covers the hotspot. */
    @Suppress("DEPRECATION")
    private fun networks(): List<Network?> = cm.allNetworks.filter {
        val c = cm.getNetworkCapabilities(it)
        c != null && !c.hasTransport(NetworkCapabilities.TRANSPORT_VPN) &&
            (c.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) || c.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))
    } + null

    private fun broadcasts(): List<InetAddress> = NetworkInterface.getNetworkInterfaces().toList()
        .filter { runCatching { it.isUp && !it.isLoopback }.getOrDefault(false) }
        .flatMap { i -> i.interfaceAddresses.mapNotNull { it.broadcast } } + InetAddress.getByName("255.255.255.255")

    private fun broadcast(s: DatagramSocket, message: ByteArray, port: Int) = broadcasts().forEach {
        runCatching { s.send(DatagramPacket(message, message.size, it, port)) }
    }

    private fun discover(fp: String, n: Network?): Route? = runCatching {
        DatagramSocket().use { s ->
            n?.bindSocket(s)
            s.broadcast = true
            s.soTimeout = 700
            val id = fp.take(16)
            val buf = DatagramPacket(ByteArray(64), 64)
            repeat(4) {
                broadcast(s, "LAPTOPUNLOCK?$id".toByteArray(), DISCOVERY_PORT)
                try {
                    s.receive(buf)
                    if (String(buf.data, 0, buf.length) == "LAPTOPUNLOCK!$id") return@runCatching Route(buf.address.hostAddress!!, n)
                } catch (_: SocketTimeoutException) {
                }
            }
            null
        }
    }.getOrNull()

    /** Tries known addresses and a broadcast on every network at once; the first proven answer wins. */
    private suspend fun search(fp: String, port: Int, hosts: List<String>): Route = coroutineScope {
        val found = Channel<Route>(Channel.UNLIMITED)
        suspend fun attempt(r: Route) {
            try {
                http(r, fp, port, "/v1/nonce", null, emptyMap(), 3000)
                found.send(r)
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
            }
        }
        val work = launch(Dispatchers.IO) {
            for (n in networks()) {
                hosts.forEach { h -> launch { attempt(Route(h, n)) } }
                launch { discover(fp, n)?.let { attempt(it) } }
            }
        }
        val waiter = async { found.receiveCatching().getOrNull() }
        work.invokeOnCompletion { found.close() }
        val r = withTimeoutOrNull(8000) { waiter.await() }
        waiter.cancel()
        work.cancel()
        r ?: throw NotReachable()
    }

    private suspend fun nonce(): Pair<Route, String> {
        val fp = prefs.getString("fp", "")!!
        val port = prefs.getInt("port", 0)
        fun fetch(r: Route) = JSONObject(http(r, fp, port, "/v1/nonce", null, emptyMap(), 2500)).getString("nonce")
        return withContext(Dispatchers.IO) {
            route?.let { r ->
                try {
                    return@withContext r to fetch(r)
                } catch (_: IOException) {
                    route = null
                }
            }
            searching.withLock {
                val r = route ?: search(fp, port, prefs.getString("hosts", "")!!.split(",").filter { it.isNotEmpty() })
                route = r
                val old = prefs.getString("hosts", "")!!.split(",")
                prefs.edit().putString("hosts", (listOf(r.host) + old).filter { it.isNotEmpty() }.distinct().take(5).joinToString(",")).apply()
                r to fetch(r)
            }
        }
    }

    // ---- requests ----

    /**
     * Sends one signed command. [approval] is a signature object the user has
     * just unlocked with a biometric; without it the device key signs.
     */
    suspend fun command(action: String, args: JSONObject = JSONObject(), approval: Signature? = null): String {
        val body = args.put("action", action).toString().toByteArray()
        // Only finding the laptop is retried. The command itself is sent once.
        val (r, nonce) = nonce()
        return withContext(Dispatchers.IO) {
            val s = approval ?: Keys.signer(Keys.DEVICE)
            s.update(signedMessage(nonce, body))
            val headers = mapOf(
                "Content-Type" to "application/json",
                "X-Device" to prefs.getString("device", "")!!,
                "X-Key" to if (approval != null) Keys.UNLOCK else Keys.DEVICE,
                "X-Nonce" to nonce,
                "X-Signature" to Base64.encodeToString(s.sign(), Base64.NO_WRAP),
            )
            http(r, prefs.getString("fp", "")!!, prefs.getInt("port", 0), "/v1/command", body, headers, 3000)
        }
    }

    suspend fun status(): JSONObject = JSONObject(command("status")).also { st ->
        prefs.edit().putString("macs", st.getJSONArray("macs").strings().joinToString(","))
            .putBoolean("allowFace", st.getBoolean("allowFace")).apply()
    }

    suspend fun pair(code: PairCode) = withContext(Dispatchers.IO) {
        val r = search(code.fingerprint, code.port, code.hosts)
        val b64 = { b: ByteArray -> Base64.encodeToString(b, Base64.NO_WRAP) }
        val body = JSONObject().put("secret", code.secret).put("name", "${Build.MANUFACTURER} ${Build.MODEL}")
            .put("deviceKey", b64(Keys.create(Keys.DEVICE))).put("unlockKey", b64(Keys.create(Keys.UNLOCK)))
        val a = JSONObject(http(r, code.fingerprint, code.port, "/v1/pair", body.toString().toByteArray(), emptyMap(), 3000))
        prefs.edit().clear()
            .putString("device", a.getString("device")).putString("name", a.getString("name"))
            .putString("macs", a.getJSONArray("macs").strings().joinToString(",")).putBoolean("allowFace", a.getBoolean("allowFace"))
            .putString("fp", code.fingerprint).putInt("port", code.port).putString("hosts", (listOf(r.host) + code.hosts).distinct().joinToString(","))
            .apply()
        route = r
    }

    /** Wake-on-LAN: works on some laptops, mostly over cable. */
    suspend fun wake() = withContext(Dispatchers.IO) {
        val macs = prefs.getString("macs", "")!!.split(",").filter { it.length == 17 }
        for (n in networks()) runCatching {
            DatagramSocket().use { s ->
                n?.bindSocket(s)
                s.broadcast = true
                for (m in macs) {
                    val b = m.split(":").map { it.toInt(16).toByte() }.toByteArray()
                    broadcast(s, ByteArray(6) { -1 } + ByteArray(96) { b[it % 6] }, 9)
                }
            }
        }
    }

    companion object {
        private const val DISCOVERY_PORT = 47801

        @SuppressLint("StaticFieldLeak") // holds the application context only
        private var instance: Laptop? = null
        fun get(c: Context) = instance ?: Laptop(c.applicationContext).also { instance = it }
    }
}

fun JSONArray.strings() = List(length()) { getString(it) }
