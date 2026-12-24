package com.phonemon.app.storage

import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

/**
 * Validates and normalizes ingest endpoint URLs and device identifiers.
 */
object ConfigValidator {
    private val DEVICE_ID_REGEX = Regex("^[A-Za-z0-9._-]{1,64}$")

    sealed class ValidationResult {
        data class Valid(val normalized: String) : ValidationResult()
        data class Invalid(val reason: String) : ValidationResult()
    }

    fun validateIngestBaseUrl(raw: String): ValidationResult {
        val trimmed = raw.trim().trimEnd('/')
        if (trimmed.isEmpty()) {
            return ValidationResult.Invalid("Enter an HTTPS ingest URL.")
        }
        val parsed = trimmed.toHttpUrlOrNull()
            ?: return ValidationResult.Invalid("Ingest URL format is invalid.")
        if (parsed.scheme != "https") {
            return ValidationResult.Invalid("Ingest URL must use HTTPS.")
        }
        if (parsed.host.isBlank()) {
            return ValidationResult.Invalid("Ingest URL must include a host.")
        }
        if (parsed.username.isNotEmpty() || parsed.password.isNotEmpty()) {
            return ValidationResult.Invalid("Ingest URL must not include credentials.")
        }
        if (parsed.query != null) {
            return ValidationResult.Invalid("Ingest URL must not include a query string.")
        }
        if (parsed.fragment != null) {
            return ValidationResult.Invalid("Ingest URL must not include a fragment.")
        }
        return ValidationResult.Valid(parsed.toString().trimEnd('/'))
    }

    fun validateDeviceId(raw: String): ValidationResult {
        val trimmed = raw.trim()
        if (!DEVICE_ID_REGEX.matches(trimmed)) {
            return ValidationResult.Invalid(
                "Device ID must contain 1 to 64 letters, digits, dots, underscores, or hyphens."
            )
        }
        return ValidationResult.Valid(trimmed)
    }

    fun validateReportIntervalMinutes(raw: String): ValidationResult {
        val trimmed = raw.trim()
        val parsed = trimmed.toIntOrNull()
            ?: return ValidationResult.Invalid("Report interval must be a whole number of minutes.")
        if (parsed < MIN_REPORT_INTERVAL_MIN || parsed > MAX_REPORT_INTERVAL_MIN) {
            return ValidationResult.Invalid(
                "Report interval must be between $MIN_REPORT_INTERVAL_MIN and $MAX_REPORT_INTERVAL_MIN minutes."
            )
        }
        return ValidationResult.Valid(parsed.toString())
    }

    const val MIN_REPORT_INTERVAL_MIN = 5
    const val MAX_REPORT_INTERVAL_MIN = 1440
    const val DEFAULT_REPORT_INTERVAL_MIN = 15
}
