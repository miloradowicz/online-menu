package onlinemenu.poc.p1

import android.util.Base64
import okhttp3.OkHttpClient
import java.net.Socket
import java.net.SocketTimeoutException
import java.security.GeneralSecurityException
import java.security.Principal
import java.security.PrivateKey
import java.security.cert.CertificateException
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.util.Date
import java.util.concurrent.TimeUnit
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLEngine
import javax.net.ssl.SSLException
import javax.net.ssl.X509ExtendedKeyManager
import javax.net.ssl.X509ExtendedTrustManager

private const val SERVER_AUTH = "1.3.6.1.5.5.7.3.1"

/**
 * Checks the server the way SPEC §9.3 says, instead of Android's standard check (which compares
 * both validity dates with the TV's own clock):
 *  - exactly root → server intermediate → server certificate, the root being the one built in;
 *  - every signature and name link in that chain;
 *  - the intermediate is a CA with pathLen=0 and marked server-auth only (its role, not its key);
 *  - expiry ("not after") of all three against the last known server time; "not before" is ignored.
 * The hostname is checked separately, by OkHttp's normal hostname verifier.
 */
class TvTrustManager(private val root: X509Certificate, private val serverTime: () -> Long) : X509ExtendedTrustManager() {

    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) = check(chain)
    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String, socket: Socket?) = check(chain)
    override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String, engine: SSLEngine?) = check(chain)

    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) = refuse()
    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String, socket: Socket?) = refuse()
    override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String, engine: SSLEngine?) = refuse()

    override fun getAcceptedIssuers(): Array<X509Certificate> = arrayOf(root)

    private fun refuse(): Nothing = throw CertificateException("the TV accepts no client connections")

    private fun fail(reason: String): Nothing = throw CertificateException("server rejected: $reason")

    fun check(chain: Array<X509Certificate>) {
        // The server sends its certificate and the intermediate; the root comes from the APK. A sent
        // copy of the root is tolerated, nothing else.
        val sent = if (chain.size == 3 && chain[2] == root) chain.copyOf(2) else chain
        if (sent.size != 2) fail("expected server certificate + intermediate, got ${chain.size} certificates")
        val leaf = sent[0]!!
        val intermediate = sent[1]!!

        try {
            intermediate.verify(root.publicKey)
            leaf.verify(intermediate.publicKey)
        } catch (e: GeneralSecurityException) {
            fail("signature check failed (${e.javaClass.simpleName})")
        }
        if (intermediate.issuerX500Principal != root.subjectX500Principal ||
            leaf.issuerX500Principal != intermediate.subjectX500Principal
        ) fail("issuer names don't chain")

        if (intermediate.basicConstraints != 0) fail("intermediate must be a CA with pathLen=0 (got ${intermediate.basicConstraints})")
        if (intermediate.extendedKeyUsage != listOf(SERVER_AUTH)) {
            fail("intermediate is not marked as the server intermediate (EKU ${intermediate.extendedKeyUsage})")
        }
        if (leaf.basicConstraints != -1) fail("server certificate must not be a CA")
        if (leaf.extendedKeyUsage?.contains(SERVER_AUTH) != true) fail("server certificate is not marked for server auth")

        val now = Date(serverTime())
        for (c in listOf(leaf, intermediate, root)) {
            if (c.notAfter.before(now)) fail("${c.subjectX500Principal.name} expired ${c.notAfter} (last known server time $now)")
        }
    }
}

/** Offers the Keystore key with its issued certificate, once there is one. */
object TvKeyManager : X509ExtendedKeyManager() {
    private fun alias(): String? = if (TvKeys.issuedCertificate() != null) TvKeys.ALIAS else null

    override fun chooseClientAlias(keyType: Array<String>?, issuers: Array<Principal>?, socket: Socket?) = alias()
    override fun chooseEngineClientAlias(keyType: Array<String>?, issuers: Array<Principal>?, engine: SSLEngine?) = alias()
    override fun getCertificateChain(alias: String?): Array<X509Certificate>? = TvKeys.issuedCertificate()?.let { arrayOf(it) }
    override fun getPrivateKey(alias: String?): PrivateKey? = if (TvKeys.hasKey()) TvKeys.privateKey() else null

    override fun getClientAliases(keyType: String?, issuers: Array<Principal>?): Array<String>? = alias()?.let { arrayOf(it) }
    override fun chooseServerAlias(keyType: String?, issuers: Array<Principal>?, socket: Socket?): String? = null
    override fun getServerAliases(keyType: String?, issuers: Array<Principal>?): Array<String>? = null
}

object Net {
    lateinit var store: Store

    val root: X509Certificate by lazy {
        val pem = Base64.decode(BuildConfig.ROOT_PEM_B64, Base64.DEFAULT)
        CertificateFactory.getInstance("X.509").generateCertificate(pem.inputStream()) as X509Certificate
    }

    @Volatile
    private var cached: OkHttpClient? = null

    /** One client with the TV's certificate, so TLS sessions and connections are reused. */
    fun client(): OkHttpClient = cached ?: build(withCertificate = true).also { cached = it }

    /**
     * Without a client certificate: for registration, time and reports, which need none
     * (SPEC §10.1). Reports then get through even when certificate authentication fails.
     */
    val plain: OkHttpClient by lazy { build(withCertificate = false) }

    /**
     * After the key or certificate changes: drop connections and TLS sessions made before. Closing a
     * TLS connection writes to the network, which Android forbids on the main thread (it crashed the
     * app on the TV), so it happens in the background.
     */
    fun reset() {
        val old = cached ?: return
        cached = null
        Thread { old.connectionPool.evictAll() }.start()
    }

    private fun build(withCertificate: Boolean): OkHttpClient {
        val trust = TvTrustManager(root) { store.serverTime }
        val keys = if (withCertificate) arrayOf(TvKeyManager) else null
        val tls = SSLContext.getInstance("TLS").apply { init(keys, arrayOf(trust), null) }
        return OkHttpClient.Builder()
            .sslSocketFactory(tls.socketFactory, trust)
            // Every server response carries the server time (SPEC §10.1).
            .addNetworkInterceptor { chain ->
                chain.proceed(chain.request()).also { r -> r.header("X-Server-Time")?.let(store::updateServerTime) }
            }
            .connectTimeout(10, TimeUnit.SECONDS)
            .readTimeout(15, TimeUnit.SECONDS)
            .build()
    }
}

/**
 * A one-line description of a failure, with its kind: TLS, timeout or network. Includes the suppressed
 * exceptions: OkHttp's "exhausted all routes" carries the real failures (e.g. the server's TLS alert)
 * only there.
 */
fun describe(t: Throwable?): String {
    if (t == null) return "unknown error"
    val all = everything(t, 0).toList()
    val kind = when {
        all.any { it is SSLException || it is CertificateException } -> "TLS"
        all.any { it is SocketTimeoutException } -> "timeout"
        else -> "network"
    }
    return "[$kind] " + chain(t, 0)
}

private fun causes(t: Throwable) = generateSequence(t) { it.cause }.take(6)

private fun everything(t: Throwable, depth: Int): Sequence<Throwable> = causes(t).flatMap { e ->
    sequenceOf(e) + if (depth < 2) e.suppressed.asSequence().flatMap { everything(it, depth + 1) } else emptySequence()
}

private fun chain(t: Throwable, depth: Int): String = causes(t).joinToString(" <- ") { e ->
    val own = "${e.javaClass.simpleName}: ${e.message}"
    val suppressed = e.suppressed
    if (suppressed.isEmpty() || depth >= 2) own else "$own [suppressed: ${suppressed.take(4).joinToString("; ") { chain(it, depth + 1) }}]"
}
