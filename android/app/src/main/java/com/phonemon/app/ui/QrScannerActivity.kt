package com.phonemon.app.ui

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Bundle
import android.widget.TextView
import androidx.activity.result.contract.ActivityResultContract
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.camera.core.CameraSelector
import androidx.camera.core.ImageAnalysis
import androidx.camera.core.ImageProxy
import androidx.camera.core.Preview
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.camera.view.PreviewView
import androidx.core.content.ContextCompat
import com.google.android.material.button.MaterialButton
import com.phonemon.app.R
import com.phonemon.app.core.QrFrameDecoder
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Full-screen CameraX QR code scanner backed by ZXing core.
 */
class QrScannerActivity : AppCompatActivity() {
    private lateinit var previewView: PreviewView
    private lateinit var txtPrompt: TextView
    private lateinit var btnCancel: MaterialButton
    private lateinit var analysisExecutor: ExecutorService

    private val decoder = QrFrameDecoder()
    private val delivered = AtomicBoolean(false)

    private val requestCameraPermission = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        if (granted) {
            startCamera()
        } else {
            txtPrompt.text = getString(R.string.qr_camera_permission_denied)
            setResult(RESULT_CANCELED)
            finish()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_qr_scanner)

        previewView = findViewById(R.id.qrPreviewView)
        txtPrompt = findViewById(R.id.txtQrPrompt)
        btnCancel = findViewById(R.id.btnQrCancel)
        analysisExecutor = Executors.newSingleThreadExecutor()

        val prompt = intent.getStringExtra(EXTRA_PROMPT)
        if (!prompt.isNullOrBlank()) {
            txtPrompt.text = prompt
        }

        btnCancel.setOnClickListener {
            setResult(RESULT_CANCELED)
            finish()
        }

        if (ContextCompat.checkSelfPermission(this, Manifest.permission.CAMERA) ==
            PackageManager.PERMISSION_GRANTED
        ) {
            startCamera()
        } else {
            requestCameraPermission.launch(Manifest.permission.CAMERA)
        }
    }

    override fun onDestroy() {
        super.onDestroy()
        if (::analysisExecutor.isInitialized) {
            analysisExecutor.shutdown()
        }
    }

    private fun startCamera() {
        val providerFuture = ProcessCameraProvider.getInstance(this)
        providerFuture.addListener(
            {
                if (isFinishing || isDestroyed) {
                    return@addListener
                }
                val cameraProvider = try {
                    providerFuture.get()
                } catch (_: Exception) {
                    // Show an unavailable camera message when CameraX fails to initialize.
                    txtPrompt.text = getString(R.string.qr_camera_unavailable)
                    return@addListener
                }

                val preview = Preview.Builder().build().also {
                    it.setSurfaceProvider(previewView.surfaceProvider)
                }

                val analysis = ImageAnalysis.Builder()
                    .setBackpressureStrategy(ImageAnalysis.STRATEGY_KEEP_ONLY_LATEST)
                    .setOutputImageFormat(ImageAnalysis.OUTPUT_IMAGE_FORMAT_YUV_420_888)
                    .build()
                    .also {
                        it.setAnalyzer(analysisExecutor) { imageProxy ->
                            analyzeFrame(imageProxy)
                        }
                    }

                try {
                    cameraProvider.unbindAll()
                    cameraProvider.bindToLifecycle(
                        this,
                        CameraSelector.DEFAULT_BACK_CAMERA,
                        preview,
                        analysis
                    )
                } catch (_: Exception) {
                    // Show an unavailable camera message when no back camera can bind to the lifecycle.
                    txtPrompt.text = getString(R.string.qr_camera_unavailable)
                }
            },
            ContextCompat.getMainExecutor(this)
        )
    }

    private fun analyzeFrame(imageProxy: ImageProxy) {
        try {
            if (delivered.get()) {
                return
            }
            val plane = imageProxy.planes.firstOrNull() ?: return
            val buffer = plane.buffer
            val bytes = ByteArray(buffer.remaining())
            buffer.get(bytes)
            val decoded = decoder.decodeLuminance(
                yPlane = bytes,
                width = imageProxy.width,
                height = imageProxy.height,
                rowStride = plane.rowStride
            )
            if (decoded != null && delivered.compareAndSet(false, true)) {
                runOnUiThread {
                    val data = Intent().putExtra(EXTRA_QR_CONTENT, decoded)
                    setResult(RESULT_OK, data)
                    finish()
                }
            }
        } finally {
            imageProxy.close()
        }
    }

    class Contract : ActivityResultContract<String, String?>() {
        override fun createIntent(context: Context, input: String): Intent {
            return Intent(context, QrScannerActivity::class.java)
                .putExtra(EXTRA_PROMPT, input)
        }

        override fun parseResult(resultCode: Int, intent: Intent?): String? {
            if (resultCode != RESULT_OK) {
                return null
            }
            return intent?.getStringExtra(EXTRA_QR_CONTENT)
        }
    }

    companion object {
        const val EXTRA_PROMPT = "com.phonemon.app.EXTRA_QR_PROMPT"
        const val EXTRA_QR_CONTENT = "com.phonemon.app.EXTRA_QR_CONTENT"
    }
}
