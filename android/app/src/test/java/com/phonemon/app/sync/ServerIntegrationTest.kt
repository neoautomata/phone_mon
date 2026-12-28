package com.phonemon.app.sync

import com.phonemon.app.core.AppSessionRecord
import com.phonemon.app.core.HeartbeatRecord
import com.phonemon.app.core.HotspotSessionRecord
import com.phonemon.app.core.MediaSessionRecord
import com.phonemon.app.core.PipSessionRecord
import com.phonemon.app.core.ReportBatchPayload
import com.phonemon.app.security.MtlsSslContextBuilder
import com.phonemon.app.security.RequestSigner
import com.sun.net.httpserver.HttpsConfigurator
import com.sun.net.httpserver.HttpsExchange
import com.sun.net.httpserver.HttpsParameters
import com.sun.net.httpserver.HttpsServer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.tls.HeldCertificate
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.File
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.nio.file.Files
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.SecureRandom
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import java.util.concurrent.Executors
import javax.net.ssl.KeyManagerFactory
import javax.net.ssl.SSLContext
import javax.net.ssl.TrustManagerFactory

/**
 * End-to-end integration test driving Android's real mTLS client, ECDSA P-256 request signer,
 * ReportBatchPayload serializer, and SyncProtocol parser against a live phonemon-server binary.
 */
class ServerIntegrationTest {
    private val jsonMedia = "application/json; charset=utf-8".toMediaType()

    @Test
    fun androidMtlsSignedPairPingReportAndReplayAgainstLiveServer() {
        val repoRoot = findRepoRoot()
        val serverDir = File(repoRoot, "server")
        assumeTrue("server module not found", File(serverDir, "go.mod").isFile)
        assumeTrue("go toolchain not available on PATH", isGoAvailable())

        val tmpDir = Files.createTempDirectory("phonemon-android-e2e-").toFile()
        val serverBin = File(tmpDir, "phonemon-server")
        val buildProc = ProcessBuilder("go", "build", "-o", serverBin.absolutePath, "./cmd/phonemon-server")
            .directory(serverDir)
            .redirectErrorStream(true)
            .start()
        val buildOutput = buildProc.inputStream.bufferedReader().use { it.readText() }
        assertEquals("go build phonemon-server failed:\n$buildOutput", 0, buildProc.waitFor())

        val backendPort = pickFreePort()
        val backendBase = "http://127.0.0.1:$backendPort"
        val serverProc = ProcessBuilder(
            serverBin.absolutePath,
            "-listen", "127.0.0.1:$backendPort",
            "-db", File(tmpDir, "server.db").absolutePath,
            "-require-cert-header=true",
            "-require-device-sig=true"
        ).redirectErrorStream(true).start()

        val ca = HeldCertificate.Builder()
            .certificateAuthority(0)
            .commonName("PhoneMon Android E2E CA")
            .build()
        val serverCert = HeldCertificate.Builder()
            .signedBy(ca)
            .commonName("localhost")
            .addSubjectAlternativeName("localhost")
            .addSubjectAlternativeName(InetAddress.getByName("127.0.0.1").hostAddress!!)
            .build()
        val clientCert = HeldCertificate.Builder()
            .signedBy(ca)
            .commonName("android-kid-e2e")
            .build()

        val plainHttp = OkHttpClient()
        var proxy: HttpsServer? = null
        var mtlsClient: OkHttpClient? = null
        try {
            waitForHealthz(plainHttp, "$backendBase/healthz")
            proxy = startMtlsReverseProxy(serverCert, ca, backendBase, plainHttp)
            val ingestBase = "https://127.0.0.1:${proxy.address.port}/ingest/v1"

            val p12Password = "android-e2e-p12".toCharArray()
            val p12Bytes = exportPkcs12(clientCert, ca, p12Password)
            val caPemBytes = ca.certificatePem().toByteArray(Charsets.UTF_8)
            mtlsClient = MtlsSslContextBuilder.buildClient(
                clientP12Bytes = p12Bytes,
                clientP12Password = p12Password,
                customCaPemBytes = caPemBytes
            )

            // 1. Create a real one-time pairing token on the live server.
            val pairToken = startPairing(plainHttp, backendBase)

            // 2. Pair using Android's real RequestSigner and MtlsSslContextBuilder.
            val deviceId = "android-kid-e2e"
            val keyPair = KeyPairGenerator.getInstance("EC").apply {
                initialize(ECGenParameterSpec("secp256r1"))
            }.generateKeyPair()
            val spkiBytes = keyPair.public.encoded
            val nowMs = System.currentTimeMillis()
            val tokenHash = RequestSigner.hashToken(pairToken)
            val spkiHash = RequestSigner.sha256Hex(spkiBytes)
            val pairCanonical = RequestSigner.canonicalPairPayload(deviceId, tokenHash, nowMs, spkiHash)
            val pairSig = RequestSigner.signEcdsaSha256(keyPair.private, pairCanonical)

            val pairBody = JSONObject()
                .put("pairing_token", pairToken)
                .put("device_id", deviceId)
                .put("device_label", "Kid Pixel")
                .put("public_key_spki_b64", Base64.getEncoder().encodeToString(spkiBytes))
                .put("hardware_backed", false)
                .put("timestamp_ms", nowMs)
                .put("signature_b64", Base64.getEncoder().encodeToString(pairSig))
                .put("app_version", "2026.12.28_0001")
                .put("platform", "android")
                .put("device_class", "mobile")
                .toString()

            mtlsClient.newCall(
                Request.Builder()
                    .url("$ingestBase/pair")
                    .post(pairBody.toRequestBody(jsonMedia))
                    .build()
            ).execute().use { resp ->
                val respBody = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                assertEquals("pair failed: $respBody", 200, resp.code)
                assertEquals("paired", JSONObject(respBody).getString("status"))
            }

            // 3. Send a real signed GET /ingest/v1/ping (seq=1).
            val pingTs = System.currentTimeMillis()
            val pingCanonical = RequestSigner.canonicalRequestPayload(
                method = "GET",
                path = "/ingest/v1/ping",
                deviceId = deviceId,
                timestampMs = pingTs,
                seq = 1L,
                bodySha256Hex = RequestSigner.sha256Hex(ByteArray(0))
            )
            val pingSig = RequestSigner.signEcdsaSha256(keyPair.private, pingCanonical)
            mtlsClient.newCall(
                Request.Builder()
                    .url("$ingestBase/ping?device_id=$deviceId&phone_time_ms=$pingTs&app_version=2026.12.28_0001")
                    .header("X-PhoneMon-Device-Id", deviceId)
                    .header("X-PhoneMon-Timestamp", pingTs.toString())
                    .header("X-PhoneMon-Seq", "1")
                    .header("X-PhoneMon-Signature", Base64.getEncoder().encodeToString(pingSig))
                    .get()
                    .build()
            ).execute().use { resp ->
                val respBody = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                assertEquals("ping failed: $respBody", 200, resp.code)
                assertTrue(JSONObject(respBody).getBoolean("paired_verified"))
            }

            // 4. Send a full Android ReportBatchPayload signed with RequestSigner (seq=2).
            val reportTs = System.currentTimeMillis()
            val startMs = reportTs - 120_000L
            val batch = ReportBatchPayload(
                batchId = "$deviceId-$reportTs-1",
                deviceId = deviceId,
                deviceLabel = "Kid Pixel",
                sentAtMs = reportTs,
                appSessions = listOf(
                    AppSessionRecord("scr-1", "system.screen_on", "Screen On", startMs, startMs + 60_000L, "screen_on"),
                    AppSessionRecord("fg-1", "com.whatsapp", "WhatsApp", startMs, startMs + 60_000L, "foreground")
                ),
                pipSessions = listOf(
                    PipSessionRecord("pip-1", "com.youtube", "YouTube", "com.whatsapp", "WhatsApp", startMs + 10_000L, startMs + 40_000L, "accessibility")
                ),
                mediaSessions = listOf(
                    MediaSessionRecord("med-1", "com.spotify.music", "Spotify", startMs, startMs + 60_000L, "locked", "earphones_bt", "Track", "Artist")
                ),
                hotspotSessions = listOf(
                    HotspotSessionRecord("hs-1", startMs, startMs + 30_000L, "broadcast")
                ),
                heartbeat = null,
                heartbeats = listOf(
                    HeartbeatRecord(startMs + 60_000L, true, true, true, true, "2026.12.28_0001", 35, "Pixel 7a", 15, "periodic", "mobile", "android", "15"),
                    HeartbeatRecord(startMs + 65_000L, true, true, true, true, "2026.12.28_0001", 35, "Pixel 7a", 15, "sync", "mobile", "android", "15")
                )
            )
            val reportJson = batch.toJsonString()
            val reportBytes = reportJson.toByteArray(Charsets.UTF_8)

            fun postSignedReport(payloadBytes: ByteArray, seq: Long): Pair<Int, String> {
                val ts = System.currentTimeMillis()
                val canonical = RequestSigner.canonicalRequestPayload(
                    method = "POST",
                    path = "/ingest/v1/report",
                    deviceId = deviceId,
                    timestampMs = ts,
                    seq = seq,
                    bodySha256Hex = RequestSigner.sha256Hex(payloadBytes)
                )
                val sig = RequestSigner.signEcdsaSha256(keyPair.private, canonical)
                mtlsClient!!.newCall(
                    Request.Builder()
                        .url("$ingestBase/report")
                        .header("X-PhoneMon-Device-Id", deviceId)
                        .header("X-PhoneMon-Timestamp", ts.toString())
                        .header("X-PhoneMon-Seq", seq.toString())
                        .header("X-PhoneMon-Signature", Base64.getEncoder().encodeToString(sig))
                        .post(payloadBytes.toRequestBody(jsonMedia))
                        .build()
                ).execute().use { resp ->
                    return resp.code to SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                }
            }

            val (reportCode, reportRespBody) = postSignedReport(reportBytes, 2L)
            assertEquals("report failed: $reportRespBody", 200, reportCode)
            val eval = SyncProtocol.evaluateReportResponse(reportCode, reportRespBody)
            assertEquals(SyncOutcomeKind.SUCCESS, eval.kind)

            // 5. Replaying seq=2 returns HTTP 409 and must NOT be classified as quarantinable.
            val (replayCode, replayBody) = postSignedReport(reportBytes, 2L)
            assertEquals(409, replayCode)
            assertFalse(
                "sequence replay 409 must not quarantine local rows: $replayBody",
                SyncProtocol.isQuarantinableReportRejection(replayCode, replayBody)
            )

            // 6. A schema-invalid row (HTTP 400) MUST be classified as quarantinable.
            val badBatchBytes = batch.copy(
                batchId = "$deviceId-$reportTs-bad",
                pipSessions = listOf(
                    PipSessionRecord("pip-bad", "com.youtube", "YouTube", "com.whatsapp", "WhatsApp", startMs, startMs + 10_000L, "invalid_source")
                )
            ).toJsonString().toByteArray(Charsets.UTF_8)
            val (badCode, badBody) = postSignedReport(badBatchBytes, 3L)
            assertEquals(400, badCode)
            assertTrue(
                "schema-invalid 400 must be quarantinable: $badBody",
                SyncProtocol.isQuarantinableReportRejection(badCode, badBody)
            )

            // 7. Query the live server timeline and verify all Android data landed.
            val tlStart = startMs - 60_000L
            val tlEnd = System.currentTimeMillis() + 60_000L
            plainHttp.newCall(
                Request.Builder()
                    .url("$backendBase/api/v1/timeline?device_id=$deviceId&start_ms=$tlStart&end_ms=$tlEnd&bucket_minutes=5")
                    .get()
                    .build()
            ).execute().use { resp ->
                val body = resp.body!!.string()
                assertEquals("timeline failed: $body", 200, resp.code)
                val tl = JSONObject(body)
                assertTrue("expected positive screen time: $body", tl.getLong("total_screen_on_ms") > 0L)
                assertTrue("expected positive hotspot time: $body", tl.getLong("total_hotspot_ms") > 0L)
                assertEquals(2, tl.getInt("total_heartbeats"))
            }
        } finally {
            mtlsClient?.dispatcher?.executorService?.shutdown()
            mtlsClient?.connectionPool?.evictAll()
            plainHttp.dispatcher.executorService.shutdown()
            plainHttp.connectionPool.evictAll()
            proxy?.stop(0)
            serverProc.destroyForcibly()
            serverProc.waitFor()
            tmpDir.deleteRecursively()
        }
    }

    private fun findRepoRoot(): File {
        var cur = File(System.getProperty("user.dir")).absoluteFile
        repeat(5) {
            if (File(cur, "server/go.mod").isFile) return cur
            cur = cur.parentFile ?: return cur
        }
        return cur
    }

    private fun isGoAvailable(): Boolean {
        return try {
            ProcessBuilder("go", "version").start().waitFor() == 0
        } catch (_: Exception) {
            false
        }
    }

    private fun pickFreePort(): Int = ServerSocket(0, 0, InetAddress.getByName("127.0.0.1")).use { it.localPort }

    private fun waitForHealthz(client: OkHttpClient, url: String) {
        val deadline = System.currentTimeMillis() + 10_000L
        while (System.currentTimeMillis() < deadline) {
            try {
                client.newCall(Request.Builder().url(url).get().build()).execute().use { resp ->
                    if (resp.code == 200) return
                }
            } catch (_: Exception) {
                // Retry until server binds.
            }
            Thread.sleep(50L)
        }
        throw AssertionError("phonemon-server did not become healthy at $url")
    }

    private fun startPairing(client: OkHttpClient, backendBase: String): String {
        client.newCall(
            Request.Builder()
                .url("$backendBase/api/v1/pairing/start")
                .header("Origin", backendBase)
                .post("{}".toRequestBody(jsonMedia))
                .build()
        ).execute().use { resp ->
            val body = resp.body!!.string()
            assertEquals("pairing/start failed: $body", 200, resp.code)
            return JSONObject(body).getString("pairing_token")
        }
    }

    private fun startMtlsReverseProxy(
        serverCert: HeldCertificate,
        ca: HeldCertificate,
        backendBase: String,
        forwardClient: OkHttpClient
    ): HttpsServer {
        val ksPass = "proxy-pass".toCharArray()
        val ks = KeyStore.getInstance("PKCS12").apply {
            load(null, null)
            setKeyEntry("server", serverCert.keyPair.private, ksPass, arrayOf(serverCert.certificate, ca.certificate))
        }
        val kmf = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm()).apply {
            init(ks, ksPass)
        }
        val ts = KeyStore.getInstance(KeyStore.getDefaultType()).apply {
            load(null, null)
            setCertificateEntry("ca", ca.certificate)
        }
        val tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm()).apply {
            init(ts)
        }
        val sslCtx = SSLContext.getInstance("TLS").apply {
            init(kmf.keyManagers, tmf.trustManagers, SecureRandom())
        }

        val server = HttpsServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.httpsConfigurator = object : HttpsConfigurator(sslCtx) {
            override fun configure(params: HttpsParameters) {
                val sslParams = sslContext.defaultSSLParameters
                sslParams.needClientAuth = true
                params.sslParameters = sslParams
            }
        }
        server.createContext("/") { exchange ->
            val httpsEx = exchange as HttpsExchange
            val path = exchange.requestURI.rawPath
            if (!path.startsWith("/ingest/v1/")) {
                exchange.sendResponseHeaders(403, -1)
                exchange.close()
                return@createContext
            }
            val query = exchange.requestURI.rawQuery?.let { "?$it" } ?: ""
            val reqBytes = exchange.requestBody.readBytes()
            val reqBuilder = Request.Builder()
                .url("$backendBase$path$query")
                .header("X-Client-Cert-CN", httpsEx.sslSession.peerPrincipal.name)
            for ((k, vals) in exchange.requestHeaders) {
                if (k.startsWith("X-PhoneMon-", ignoreCase = true) || k.equals("Content-Type", ignoreCase = true)) {
                    for (v in vals) reqBuilder.addHeader(k, v)
                }
            }
            if (exchange.requestMethod.equals("POST", ignoreCase = true)) {
                reqBuilder.post(reqBytes.toRequestBody(jsonMedia))
            } else {
                reqBuilder.get()
            }
            forwardClient.newCall(reqBuilder.build()).execute().use { resp ->
                val respBytes = resp.body?.bytes() ?: ByteArray(0)
                exchange.responseHeaders.set("Content-Type", resp.header("Content-Type") ?: "application/json")
                exchange.sendResponseHeaders(resp.code, respBytes.size.toLong())
                exchange.responseBody.use { it.write(respBytes) }
            }
        }
        server.executor = Executors.newCachedThreadPool()
        server.start()
        return server
    }

    private fun exportPkcs12(clientCert: HeldCertificate, ca: HeldCertificate, password: CharArray): ByteArray {
        val ks = KeyStore.getInstance("PKCS12")
        ks.load(null, null)
        ks.setKeyEntry("client", clientCert.keyPair.private, password, arrayOf(clientCert.certificate, ca.certificate))
        val out = ByteArrayOutputStream()
        ks.store(out, password)
        return out.toByteArray()
    }
}
