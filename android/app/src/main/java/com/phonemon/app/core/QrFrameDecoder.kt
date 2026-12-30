package com.phonemon.app.core

import com.google.zxing.BarcodeFormat
import com.google.zxing.BinaryBitmap
import com.google.zxing.DecodeHintType
import com.google.zxing.PlanarYUVLuminanceSource
import com.google.zxing.ReaderException
import com.google.zxing.common.HybridBinarizer
import com.google.zxing.qrcode.QRCodeReader

/**
 * Decodes QR codes from raw Y-plane luminance frames without Android framework dependencies.
 */
class QrFrameDecoder {
    private val reader = QRCodeReader()
    private val hints: Map<DecodeHintType, Any> = mapOf(
        DecodeHintType.POSSIBLE_FORMATS to listOf(BarcodeFormat.QR_CODE),
        DecodeHintType.CHARACTER_SET to "UTF-8",
        DecodeHintType.TRY_HARDER to true
    )

    /**
     * Decodes a QR code from a grayscale or YUV Y-plane byte buffer.
     * Returns null when dimensions are invalid or no QR code is present.
     */
    fun decodeLuminance(
        yPlane: ByteArray,
        width: Int,
        height: Int,
        rowStride: Int = width
    ): String? {
        if (width <= 0 || height <= 0 || rowStride < width) {
            return null
        }
        val requiredBytes = (height - 1).toLong() * rowStride.toLong() + width.toLong()
        if (requiredBytes > yPlane.size.toLong()) {
            return null
        }

        val compact = compactRows(yPlane, width, height, rowStride)
        val source = PlanarYUVLuminanceSource(
            compact,
            width,
            height,
            0,
            0,
            width,
            height,
            false
        )
        val bitmap = BinaryBitmap(HybridBinarizer(source))
        return try {
            val result = reader.decode(bitmap, hints)
            result.text?.takeIf { it.isNotEmpty() }
        } catch (_: ReaderException) {
            // Return null when the camera frame does not contain a readable QR code.
            null
        } finally {
            reader.reset()
        }
    }

    private fun compactRows(
        yPlane: ByteArray,
        width: Int,
        height: Int,
        rowStride: Int
    ): ByteArray {
        if (rowStride == width && yPlane.size == width * height) {
            return yPlane
        }
        val out = ByteArray(width * height)
        for (row in 0 until height) {
            System.arraycopy(yPlane, row * rowStride, out, row * width, width)
        }
        return out
    }
}
