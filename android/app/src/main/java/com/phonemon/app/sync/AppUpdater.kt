package com.phonemon.app.sync

import android.content.Context
import com.phonemon.app.BuildConfig
import com.phonemon.app.security.ClientCertStore
import com.phonemon.app.security.DeviceKeyStore
import com.phonemon.app.security.MtlsSslContextBuilder
import com.phonemon.app.security.RequestSigner
import com.phonemon.app.storage.AppConfig
import com.phonemon.app.storage.ConfigValidator
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.OkHttpClient
import okhttp3.Request
import org.json.JSONException
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.io.IOException
import java.security.GeneralSecurityException
import java.security.MessageDigest
import java.util.Locale

/**
 * Checks for, downloads, and verifies PhoneMon APK updates from the configured server.
 */
object AppUpdater {
    const val MAX_APK_BYTES: Long = 100L * 1024L * 1024L
    private const val UPDATE_DIR_NAME = "updates"
    private const val UPDATE_APK_NAME = "phonemon-update.apk"
    private const val UPDATE_TMP_NAME = "phonemon-update.apk.tmp"
    private const val HEADER_APK_SHA256 = "X-PhoneMon-APK-SHA256"

    private val VERSION_REGEX = Regex("""^(\d{4}\.\d{2}\.\d{2}_\d{4})(?:-([0-9a-fA-F]+))?$""")
    private val SHA256_REGEX = Regex("""^[0-9a-fA-F]{64}$""")

    data class ParsedVersion(
        val timestamp: String,
        val commitHash: String
    )

    data class UpdateMetadata(
        val version: String,
        val filename: String,
        val sizeBytes: Long,
        val sha256: String
    )

    sealed class CheckResult {
        data class UpdateAvailable(val metadata: UpdateMetadata) : CheckResult()
        data class UpToDate(val currentVersion: String, val remoteVersion: String) : CheckResult()
        data class Unavailable(val message: String) : CheckResult()
        data class Error(val message: String) : CheckResult()
    }

    sealed class DownloadResult {
        data class Success(val apkFile: File, val metadata: UpdateMetadata) : DownloadResult()
        data class Error(val message: String) : DownloadResult()
    }

    fun parseVersion(raw: String): ParsedVersion? {
        val match = VERSION_REGEX.matchEntire(raw.trim()) ?: return null
        return ParsedVersion(
            timestamp = match.groupValues[1],
            commitHash = match.groupValues[2].lowercase()
        )
    }

    fun isUpdateAvailable(currentVersion: String, remoteVersion: String): Boolean {
        val curTrim = currentVersion.trim()
        val remTrim = remoteVersion.trim()
        if (remTrim.isEmpty()) return false

        val curParsed = parseVersion(curTrim)
        val remParsed = parseVersion(remTrim)
        if (curParsed != null && remParsed != null) {
            val cmp = remParsed.timestamp.compareTo(curParsed.timestamp)
            if (cmp > 0) return true
            if (cmp < 0) return false
            return curParsed.commitHash.isNotEmpty() &&
                remParsed.commitHash.isNotEmpty() &&
                curParsed.commitHash != remParsed.commitHash
        }
        if (remParsed != null && curParsed == null) {
            return true
        }
        return remTrim != curTrim
    }

    fun parseLatestMetadata(body: String): UpdateMetadata? {
        val trimmed = body.trim()
        if (trimmed.isEmpty()) return null
        return try {
            val json = JSONObject(trimmed)
            val version = json.optString("version", "").trim()
            val filename = json.optString("filename", "").trim()
            val sizeBytes = json.optLong("size_bytes", -1L)
            val sha256 = json.optString("sha256", "").trim().lowercase()
            if (version.isEmpty() || filename.isEmpty()) return null
            if (sizeBytes < 4L || sizeBytes > MAX_APK_BYTES) return null
            if (!SHA256_REGEX.matches(sha256)) return null
            UpdateMetadata(
                version = version,
                filename = filename,
                sizeBytes = sizeBytes,
                sha256 = sha256
            )
        } catch (_: JSONException) {
            // Return null for malformed JSON so the caller reports invalid server metadata.
            null
        }
    }

    fun formatSize(bytes: Long): String {
        if (bytes < 1024L) return "$bytes B"
        val kb = bytes / 1024.0
        if (kb < 1024.0) return String.format(Locale.US, "%.1f KB", kb)
        val mb = kb / 1024.0
        return String.format(Locale.US, "%.1f MB", mb)
    }

    fun getDownloadedApk(context: Context): File? {
        val file = File(File(context.cacheDir, UPDATE_DIR_NAME), UPDATE_APK_NAME)
        return if (file.isFile && file.length() >= 4L) file else null
    }

    fun verifyFileSha256(file: File, expectedSha256: String): Boolean {
        val normalized = expectedSha256.trim().lowercase()
        if (!SHA256_REGEX.matches(normalized) || !file.isFile) return false
        return try {
            val md = MessageDigest.getInstance("SHA-256")
            file.inputStream().use { input ->
                val buf = ByteArray(16 * 1024)
                while (true) {
                    val read = input.read(buf)
                    if (read <= 0) break
                    md.update(buf, 0, read)
                }
            }
            bytesToHex(md.digest()) == normalized
        } catch (_: Exception) {
            // Treat unreadable files or digest errors as a failed SHA-256 check.
            false
        }
    }

    fun checkForUpdate(
        context: Context,
        currentVersion: String = BuildConfig.VERSION_NAME
    ): CheckResult {
        val config = AppConfig(context)
        val urlValidation = ConfigValidator.validateIngestBaseUrl(config.ingestBaseUrl)
        if (urlValidation is ConfigValidator.ValidationResult.Invalid) {
            return CheckResult.Error(urlValidation.reason)
        }
        val baseUrl = (urlValidation as ConfigValidator.ValidationResult.Valid).normalized
        val latestUrl = "$baseUrl/app/latest"

        var client: OkHttpClient? = null
        return try {
            client = buildClient(context, readTimeoutSec = 30, callTimeoutSec = 60)
            SyncRunner.withNetworkLock {
                val req = buildGetRequest(latestUrl, config)
                client.newCall(req).execute().use { resp ->
                    val body = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                    if (resp.code == 404) {
                        return@withNetworkLock CheckResult.Unavailable("Server has no Android update available.")
                    }
                    if (!resp.isSuccessful) {
                        val detail = SyncProtocol.truncateStatus(body)
                        val msg = if (detail.isEmpty()) "HTTP ${resp.code}" else "HTTP ${resp.code}: $detail"
                        return@withNetworkLock CheckResult.Error(SyncProtocol.truncateStatus("Update check failed ($msg)."))
                    }
                    val meta = parseLatestMetadata(body)
                        ?: return@withNetworkLock CheckResult.Error("Server returned invalid update metadata.")
                    if (isUpdateAvailable(currentVersion, meta.version)) {
                        CheckResult.UpdateAvailable(meta)
                    } else {
                        CheckResult.UpToDate(currentVersion = currentVersion, remoteVersion = meta.version)
                    }
                }
            }
        } catch (e: GeneralSecurityException) {
            CheckResult.Error(SyncProtocol.truncateStatus("TLS error: ${e.message ?: e.javaClass.simpleName}"))
        } catch (e: IOException) {
            CheckResult.Error(SyncProtocol.truncateStatus("Update check failed: ${e.message ?: e.javaClass.simpleName}"))
        } catch (e: Exception) {
            CheckResult.Error(SyncProtocol.truncateStatus("Update check failed: ${e.message ?: e.javaClass.simpleName}"))
        } finally {
            closeClient(client)
        }
    }

    fun downloadUpdate(context: Context, metadata: UpdateMetadata): DownloadResult {
        val config = AppConfig(context)
        val urlValidation = ConfigValidator.validateIngestBaseUrl(config.ingestBaseUrl)
        if (urlValidation is ConfigValidator.ValidationResult.Invalid) {
            return DownloadResult.Error(urlValidation.reason)
        }
        val baseUrl = (urlValidation as ConfigValidator.ValidationResult.Valid).normalized
        val downloadUrl = "$baseUrl/app/download"

        val updateDir = File(context.cacheDir, UPDATE_DIR_NAME)
        if (!updateDir.exists() && !updateDir.mkdirs()) {
            return DownloadResult.Error("Cannot create local update cache directory.")
        }
        val finalFile = File(updateDir, UPDATE_APK_NAME)
        if (verifyFileSha256(finalFile, metadata.sha256)) {
            return DownloadResult.Success(finalFile, metadata)
        }

        val tmpFile = File(updateDir, UPDATE_TMP_NAME)
        var client: OkHttpClient? = null
        return try {
            client = buildClient(context, readTimeoutSec = 120, callTimeoutSec = 180)
            SyncRunner.withNetworkLock {
                val req = buildGetRequest(downloadUrl, config)
                client.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) {
                        val body = SyncProtocol.readBoundedUtf8(resp.body?.byteStream())
                        val detail = SyncProtocol.truncateStatus(body)
                        val msg = if (detail.isEmpty()) "HTTP ${resp.code}" else "HTTP ${resp.code}: $detail"
                        return@withNetworkLock DownloadResult.Error(SyncProtocol.truncateStatus("Download failed ($msg)."))
                    }
                    val headerHash = resp.header(HEADER_APK_SHA256)?.trim()?.lowercase()
                    if (!headerHash.isNullOrEmpty() && headerHash != metadata.sha256.lowercase()) {
                        return@withNetworkLock DownloadResult.Error("Server APK digest changed during download. Check for updates again.")
                    }
                    val bodyStream = resp.body?.byteStream()
                        ?: return@withNetworkLock DownloadResult.Error("Server returned an empty APK response.")

                    val md = MessageDigest.getInstance("SHA-256")
                    var totalBytes = 0L
                    FileOutputStream(tmpFile).use { out ->
                        val buf = ByteArray(16 * 1024)
                        while (true) {
                            val read = bodyStream.read(buf)
                            if (read <= 0) break
                            totalBytes += read
                            if (totalBytes > MAX_APK_BYTES) {
                                throw IOException("Downloaded APK exceeds the 100 MiB size limit.")
                            }
                            md.update(buf, 0, read)
                            out.write(buf, 0, read)
                        }
                        out.fd.sync()
                    }
                    if (totalBytes != metadata.sizeBytes) {
                        deleteTempFileBestEffort(tmpFile)
                        return@withNetworkLock DownloadResult.Error("Downloaded APK size does not match server metadata.")
                    }
                    val actualSha = bytesToHex(md.digest())
                    if (actualSha != metadata.sha256.lowercase()) {
                        deleteTempFileBestEffort(tmpFile)
                        return@withNetworkLock DownloadResult.Error("The downloaded APK failed the SHA-256 check.")
                    }
                    if (!tmpFile.renameTo(finalFile)) {
                        deleteTempFileBestEffort(tmpFile)
                        return@withNetworkLock DownloadResult.Error("Cannot finalize downloaded APK file.")
                    }
                    DownloadResult.Success(finalFile, metadata)
                }
            }
        } catch (e: GeneralSecurityException) {
            deleteTempFileBestEffort(tmpFile)
            DownloadResult.Error(SyncProtocol.truncateStatus("TLS error: ${e.message ?: e.javaClass.simpleName}"))
        } catch (e: IOException) {
            deleteTempFileBestEffort(tmpFile)
            DownloadResult.Error(SyncProtocol.truncateStatus("Download failed: ${e.message ?: e.javaClass.simpleName}"))
        } catch (e: Exception) {
            deleteTempFileBestEffort(tmpFile)
            DownloadResult.Error(SyncProtocol.truncateStatus("Download failed: ${e.message ?: e.javaClass.simpleName}"))
        } finally {
            closeClient(client)
        }
    }

    private fun deleteTempFileBestEffort(file: File) {
        if (file.exists() && !file.delete()) {
            // Ignore failed temp cleanup because the next download overwrites the same path.
        }
    }

    private fun buildClient(
        context: Context,
        readTimeoutSec: Long,
        callTimeoutSec: Long
    ): OkHttpClient {
        val store = ClientCertStore(context)
        val snapshot = store.loadTlsSnapshot()
        return try {
            MtlsSslContextBuilder.buildClient(
                clientP12Bytes = snapshot.p12Bytes,
                clientP12Password = snapshot.p12Password,
                customCaPemBytes = snapshot.customCaBytes,
                readTimeoutSec = readTimeoutSec,
                callTimeoutSec = callTimeoutSec
            )
        } finally {
            snapshot.clear()
        }
    }

    private fun buildGetRequest(fullUrl: String, config: AppConfig): Request {
        val builder = Request.Builder().url(fullUrl).get()
        if (config.isPaired && config.deviceId.isNotBlank()) {
            val path = fullUrl.toHttpUrlOrNull()?.encodedPath ?: "/"
            val timestampMs = System.currentTimeMillis()
            val seq = config.nextSequenceNumber()
            val bodyHash = RequestSigner.sha256Hex(ByteArray(0))
            val canonical = RequestSigner.canonicalRequestPayload(
                "GET",
                path,
                config.deviceId,
                timestampMs,
                seq,
                bodyHash
            )
            val sig = DeviceKeyStore().sign(canonical, config.activeKeyAlias)
            builder
                .header(RequestSigner.HEADER_DEVICE_ID, config.deviceId)
                .header(RequestSigner.HEADER_TIMESTAMP, timestampMs.toString())
                .header(RequestSigner.HEADER_SEQ, seq.toString())
                .header(RequestSigner.HEADER_SIGNATURE, RequestSigner.encodeBase64(sig))
        }
        return builder.build()
    }

    private fun closeClient(client: OkHttpClient?) {
        if (client == null) return
        client.dispatcher.executorService.shutdown()
        client.connectionPool.evictAll()
    }

    private fun bytesToHex(bytes: ByteArray): String {
        val sb = StringBuilder(bytes.size * 2)
        for (b in bytes) {
            sb.append(String.format("%02x", b))
        }
        return sb.toString()
    }
}
