package com.phonemon.app.core

import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class QrFrameDecoderTest {
    private val decoder = QrFrameDecoder()

    @Test
    fun decodesContiguousLuminanceQrFrame() {
        val payload = "phonemon://pair?token=abc123&url=https%3A%2F%2Fmon.example.com%2Fingest%2Fv1"
        val size = 256
        val yPlane = renderQrToLuminance(payload, size, rowStride = size)

        assertEquals(payload, decoder.decodeLuminance(yPlane, size, size))
    }

    @Test
    fun decodesPaddedRowStrideLuminanceQrFrame() {
        val payload = "phonemon://unlock?device_id=kid-phone&nonce=n1&exp=1700000000&sig=AAAA"
        val size = 256
        val rowStride = size + 32
        val yPlane = renderQrToLuminance(payload, size, rowStride = rowStride)

        assertEquals(payload, decoder.decodeLuminance(yPlane, size, size, rowStride))
    }

    @Test
    fun returnsNullForBlankAndInvalidFrames() {
        val blank = ByteArray(128 * 128) { 0xFF.toByte() }
        assertNull(decoder.decodeLuminance(blank, 128, 128))
        assertNull(decoder.decodeLuminance(blank, 0, 128))
        assertNull(decoder.decodeLuminance(blank, 128, 0))
        assertNull(decoder.decodeLuminance(blank, 128, 128, rowStride = 64))
        assertNull(decoder.decodeLuminance(ByteArray(10), 128, 128))
    }

    private fun renderQrToLuminance(content: String, size: Int, rowStride: Int): ByteArray {
        val matrix = QRCodeWriter().encode(content, BarcodeFormat.QR_CODE, size, size)
        val out = ByteArray(rowStride * size) { 0xFF.toByte() }
        for (y in 0 until size) {
            val rowOffset = y * rowStride
            for (x in 0 until size) {
                out[rowOffset + x] = if (matrix.get(x, y)) 0x00 else 0xFF.toByte()
            }
        }
        return out
    }
}
