package com.phonemon.app.security

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class QrQueryParserTest {

    @Test
    fun parsesEncodedKeyValuePairsAndEmptySegments() {
        val parsed = QrQueryParser.parse("token=abc%20123&&url=https%3A%2F%2Fexample.com%2Fingest&flag")
        assertEquals(
            mapOf(
                "token" to "abc 123",
                "url" to "https://example.com/ingest",
                "flag" to ""
            ),
            parsed
        )
    }

    @Test
    fun returnsNullOnMalformedPercentEncoding() {
        assertNull(QrQueryParser.parse("token=%ZZ"))
        assertNull(QrQueryParser.parse("%ZZ=value"))
    }
}
