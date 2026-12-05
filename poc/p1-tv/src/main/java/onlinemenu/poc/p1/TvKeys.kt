package onlinemenu.poc.p1

import android.os.Build
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyInfo
import android.security.keystore.KeyProperties
import org.bouncycastle.asn1.x500.X500Name
import org.bouncycastle.asn1.x509.AlgorithmIdentifier
import org.bouncycastle.operator.ContentSigner
import org.bouncycastle.operator.DefaultSignatureAlgorithmIdentifierFinder
import org.bouncycastle.pkcs.jcajce.JcaPKCS10CertificationRequestBuilder
import java.io.OutputStream
import java.security.KeyFactory
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.PublicKey
import java.security.Signature
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec

/**
 * The TV's key in the Android Keystore (SPEC §9.5, §14.5): EC P-256, signing only, no validity
 * dates, never exportable. The signed certificate is stored in the same Keystore entry.
 */
object TvKeys {
    const val ALIAS = "tv"

    private fun keyStore(): KeyStore = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }

    fun hasKey(): Boolean = keyStore().containsAlias(ALIAS)

    fun generate(alias: String = ALIAS, strongBox: Boolean = false) {
        val spec = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
            .setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1"))
            // DIGEST_NONE: in a TLS handshake, Android's TLS stack hashes the data itself and asks the
            // Keystore for a raw ECDSA signature. Without it, client authentication fails.
            .setDigests(KeyProperties.DIGEST_NONE, KeyProperties.DIGEST_SHA256)
            .setIsStrongBoxBacked(strongBox)
            .build()
        KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, "AndroidKeyStore").apply {
            initialize(spec)
            generateKeyPair()
        }
    }

    fun delete(alias: String = ALIAS) = keyStore().deleteEntry(alias)

    fun privateKey(alias: String = ALIAS): PrivateKey = keyStore().getKey(alias, null) as PrivateKey

    fun publicKey(): PublicKey = keyStore().getCertificate(ALIAS).publicKey

    /** The certificate the server issued, or null while only the Keystore's placeholder is there. */
    fun issuedCertificate(): X509Certificate? {
        val ks = keyStore()
        if (!ks.containsAlias(ALIAS)) return null
        val cert = ks.getCertificate(ALIAS) as? X509Certificate ?: return null
        return cert.takeIf { it.issuerX500Principal != it.subjectX500Principal }
    }

    fun storeCertificate(cert: X509Certificate) {
        keyStore().setKeyEntry(ALIAS, privateKey(), null, arrayOf(cert))
    }

    /** Whether the key permits the raw signatures a TLS handshake needs (keys from the first build don't). */
    fun allowsTlsSigning(): Boolean {
        val key = privateKey()
        val info = KeyFactory.getInstance(key.algorithm, "AndroidKeyStore").getKeySpec(key, KeyInfo::class.java)
        return KeyProperties.DIGEST_NONE in info.digests
    }

    /** "Software", "TEE", "StrongBox" … where the key lives. */
    fun securityLevel(alias: String = ALIAS): String {
        val key = privateKey(alias)
        val info = KeyFactory.getInstance(key.algorithm, "AndroidKeyStore").getKeySpec(key, KeyInfo::class.java)
        return if (Build.VERSION.SDK_INT >= 31) {
            when (info.securityLevel) {
                KeyProperties.SECURITY_LEVEL_SOFTWARE -> "software"
                KeyProperties.SECURITY_LEVEL_TRUSTED_ENVIRONMENT -> "TEE (secure hardware)"
                KeyProperties.SECURITY_LEVEL_STRONGBOX -> "StrongBox"
                KeyProperties.SECURITY_LEVEL_UNKNOWN_SECURE -> "secure hardware (unknown kind)"
                else -> "unknown"
            }
        } else {
            @Suppress("DEPRECATION")
            if (info.isInsideSecureHardware) "secure hardware" else "software"
        }
    }

    /** A PKCS#10 certificate request, signed inside the Keystore. */
    fun certificateRequest(): ByteArray {
        val signer = object : ContentSigner {
            private val sig = Signature.getInstance("SHA256withECDSA").apply { initSign(privateKey()) }
            private val out = object : OutputStream() {
                override fun write(b: Int) = sig.update(b.toByte())
                override fun write(b: ByteArray, off: Int, len: Int) = sig.update(b, off, len)
            }

            override fun getAlgorithmIdentifier(): AlgorithmIdentifier =
                DefaultSignatureAlgorithmIdentifierFinder().find("SHA256withECDSA")

            override fun getOutputStream(): OutputStream = out
            override fun getSignature(): ByteArray = sig.sign()
        }
        return JcaPKCS10CertificationRequestBuilder(X500Name("CN=Online Menu TV"), publicKey())
            .build(signer).encoded
    }

    /** The code shown on screen: first 8 Base32 characters of SHA-256(public key), as ABCD-EFGH (SPEC §2). */
    fun code(): String {
        val sum = MessageDigest.getInstance("SHA-256").digest(publicKey().encoded)
        val alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
        var bits = 0L
        for (i in 0 until 5) bits = (bits shl 8) or (sum[i].toLong() and 0xff) // 40 bits = 8 characters
        val s = (7 downTo 0).map { alphabet[((bits shr (it * 5)) and 31).toInt()] }.joinToString("")
        return s.substring(0, 4) + "-" + s.substring(4)
    }
}
