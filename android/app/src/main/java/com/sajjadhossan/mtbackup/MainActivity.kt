package com.sajjadhossan.mtbackup

import android.Manifest
import android.annotation.SuppressLint
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.graphics.Bitmap
import android.graphics.Color
import android.graphics.pdf.PdfRenderer
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.os.ParcelFileDescriptor
import android.os.PowerManager
import android.provider.Settings
import android.util.Base64
import android.util.Log
import android.view.View
import android.webkit.JavascriptInterface
import android.webkit.MimeTypeMap
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import androidx.activity.OnBackPressedCallback
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.core.content.ContextCompat
import androidx.core.content.FileProvider
import androidx.core.content.edit
import java.io.ByteArrayOutputStream
import java.io.File

class MainActivity : AppCompatActivity() {

    private lateinit var webView: WebView
    private lateinit var onboarding: ScrollView
    private lateinit var loading: LinearLayout
    private lateinit var loadingText: TextView
    private lateinit var btnStorage: Button
    private lateinit var btnNotif: Button
    private lateinit var btnBattery: Button
    private lateinit var btnContinue: Button

    private val prefs by lazy { getSharedPreferences("mtbackup", Context.MODE_PRIVATE) }
    private val handler = Handler(Looper.getMainLooper())
    private var loadedUrl: String? = null
    private var receiverRegistered = false
    private var pollAttempts = 0

    private val notifPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { refreshOnboarding() }

    private val legacyStoragePermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { refreshOnboarding() }

    private val readyReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context?, intent: Intent?) {
            when (intent?.action) {
                EngineService.ACTION_ENGINE_READY -> {
                    pollAttempts = 0
                    tryLoadWeb()
                }
                EngineService.ACTION_ENGINE_ERROR -> {
                    val msg = intent.getStringExtra("message") ?: "ইঞ্জিন চালু করা যায়নি — আবার চেষ্টা হচ্ছে…"
                    loadingText.text = msg
                    if (webView.visibility != View.VISIBLE) showLoading(msg)
                }
            }
        }
    }

    private val pollRunnable = object : Runnable {
        override fun run() {
            if (isFinishing || isDestroyed) return
            if (!tryLoadWeb()) {
                pollAttempts++
                if (pollAttempts < 80) {
                    handler.postDelayed(this, 500)
                } else {
                    loadingText.text = "ইঞ্জিন চালু হতে দেরি হচ্ছে… অ্যাপটি বন্ধ করে আবার খুলুন"
                }
            }
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_main)

        webView = findViewById(R.id.webView)
        onboarding = findViewById(R.id.onboardingView)
        loading = findViewById(R.id.loadingView)
        loadingText = findViewById(R.id.loadingText)
        btnStorage = findViewById(R.id.btnStorage)
        btnNotif = findViewById(R.id.btnNotif)
        btnBattery = findViewById(R.id.btnBattery)
        btnContinue = findViewById(R.id.btnContinue)

        setupWebView()

        btnStorage.setOnClickListener { requestStorage() }
        btnNotif.setOnClickListener { requestNotifications() }
        btnBattery.setOnClickListener { requestIgnoreBattery() }
        btnContinue.setOnClickListener {
            if (!hasStorageAccess()) {
                toast("আগে “সব ফাইল অ্যাক্সেস” অনুমতি দিন")
                requestStorage()
                return@setOnClickListener
            }
            prefs.edit { putBoolean("onboarded", true) }
            onboarding.visibility = View.GONE
            if (!EngineService.running) {
                clearStaleEngine()
                EngineService.start(this)
            }
            showLoading("ইঞ্জিন চালু হচ্ছে…")
            startPolling()
        }

        onBackPressedDispatcher.addCallback(this, object : OnBackPressedCallback(true) {
            override fun handleOnBackPressed() {
                if (webView.visibility == View.VISIBLE && webView.canGoBack()) {
                    webView.goBack()
                } else {
                    isEnabled = false
                    onBackPressedDispatcher.onBackPressed()
                }
            }
        })
    }

    @SuppressLint("SetJavaScriptEnabled")
    private fun setupWebView() {
        webView.settings.javaScriptEnabled = true
        webView.settings.domStorageEnabled = true
        webView.settings.allowFileAccess = false
        webView.settings.allowContentAccess = false
        webView.settings.loadWithOverviewMode = true
        webView.settings.useWideViewPort = true
        webView.settings.mediaPlaybackRequiresUserGesture = false
        webView.setBackgroundColor(0xFF070D1A.toInt())
        webView.webChromeClient = WebChromeClient()
        webView.addJavascriptInterface(NativeBridge(), "MTBackupNative")
        webView.setDownloadListener { url, _, _, mimetype, _ ->
            try {
                val uri = Uri.parse(url)
                val intent = Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, mimetype ?: "*/*")
                    addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                startActivity(intent)
            } catch (e: Exception) {
                toast("ডাউনলোড শুরু করা যায়নি")
            }
        }
        webView.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                val uri = request.url
                val host = uri.host ?: ""
                if (host == "127.0.0.1" || host == "localhost") return false
                return try {
                    startActivity(Intent(Intent.ACTION_VIEW, uri))
                    true
                } catch (e: Exception) {
                    true
                }
            }

            override fun onPageFinished(view: WebView?, url: String?) {
                super.onPageFinished(view, url)
                if (webView.visibility == View.VISIBLE) {
                    loading.visibility = View.GONE
                }
            }
        }
    }

    override fun onStart() {
        super.onStart()
        if (!receiverRegistered) {
            val filter = IntentFilter().apply {
                addAction(EngineService.ACTION_ENGINE_READY)
                addAction(EngineService.ACTION_ENGINE_ERROR)
            }
            ContextCompat.registerReceiver(this, readyReceiver, filter, ContextCompat.RECEIVER_NOT_EXPORTED)
            receiverRegistered = true
        }
    }

    override fun onResume() {
        super.onResume()
        if (!prefs.getBoolean("onboarded", false)) {
            handler.removeCallbacks(pollRunnable)
            onboarding.visibility = View.VISIBLE
            webView.visibility = View.GONE
            loading.visibility = View.GONE
            refreshOnboarding()
            return
        }
        onboarding.visibility = View.GONE
        if (EngineService.running) {
            if (!tryLoadWeb()) {
                showLoading("ইঞ্জিন চালু হচ্ছে…")
                startPolling()
            }
        } else {
            clearStaleEngine()
            EngineService.start(this)
            showLoading("ইঞ্জিন চালু হচ্ছে…")
            startPolling()
        }
    }

    override fun onStop() {
        super.onStop()
        handler.removeCallbacks(pollRunnable)
        if (receiverRegistered) {
            try {
                unregisterReceiver(readyReceiver)
            } catch (e: Exception) {
                // ignore
            }
            receiverRegistered = false
        }
    }

    private fun clearStaleEngine() {
        prefs.edit {
            remove("engine_url")
            remove("engine_token")
        }
        loadedUrl = null
    }

    private fun showLoading(message: String) {
        loadingText.text = message
        loading.visibility = View.VISIBLE
        webView.visibility = View.GONE
        onboarding.visibility = View.GONE
    }

    private fun startPolling() {
        handler.removeCallbacks(pollRunnable)
        pollAttempts = 0
        handler.postDelayed(pollRunnable, 350)
    }

    private fun tryLoadWeb(): Boolean {
        if (!prefs.getBoolean("onboarded", false)) return false
        val url = prefs.getString("engine_url", null)
        val token = prefs.getString("engine_token", null)
        if (url.isNullOrEmpty()) return false
        val full = if (token.isNullOrEmpty()) url else "$url/?token=$token"
        if (loadedUrl != full) {
            loadedUrl = full
            onboarding.visibility = View.GONE
            loading.visibility = View.GONE
            webView.visibility = View.VISIBLE
            webView.loadUrl(full)
        } else {
            loading.visibility = View.GONE
            webView.visibility = View.VISIBLE
        }
        return true
    }

    /* ---------------- Permissions ---------------- */

    private fun hasStorageAccess(): Boolean {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            Environment.isExternalStorageManager()
        } else {
            ContextCompat.checkSelfPermission(this, Manifest.permission.READ_EXTERNAL_STORAGE) == PackageManager.PERMISSION_GRANTED
        }
    }

    private fun requestStorage() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            try {
                startActivity(
                    Intent(
                        Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                        Uri.parse("package:$packageName")
                    )
                )
            } catch (e: Exception) {
                try {
                    startActivity(Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION))
                } catch (e2: Exception) {
                    toast("সেটিংস খোলা যায়নি")
                }
            }
        } else {
            legacyStoragePermission.launch(Manifest.permission.READ_EXTERNAL_STORAGE)
        }
    }

    private fun hasNotifPermission(): Boolean {
        return if (Build.VERSION.SDK_INT >= 33) {
            ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED
        } else {
            true
        }
    }

    private fun requestNotifications() {
        if (Build.VERSION.SDK_INT >= 33) {
            notifPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }

    private fun isIgnoringBattery(): Boolean {
        val pm = getSystemService(PowerManager::class.java)
        return pm.isIgnoringBatteryOptimizations(packageName)
    }

    private fun requestIgnoreBattery() {
        if (isIgnoringBattery()) return
        try {
            startActivity(
                Intent(
                    Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
                    Uri.parse("package:$packageName")
                )
            )
        } catch (e: Exception) {
            try {
                startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
            } catch (e2: Exception) {
                toast("সেটিংস খোলা যায়নি")
            }
        }
    }

    private fun refreshOnboarding() {
        val storageOk = hasStorageAccess()
        val notifOk = hasNotifPermission()
        val batteryOk = isIgnoringBattery()

        btnStorage.text = if (storageOk) "অনুমতি দেওয়া হয়েছে ✓" else "অনুমতি দিন"
        btnStorage.isEnabled = !storageOk
        btnStorage.alpha = if (storageOk) 0.6f else 1f

        btnNotif.text = if (notifOk) "অনুমতি দেওয়া হয়েছে ✓" else "অনুমতি দিন"
        btnNotif.isEnabled = !notifOk
        btnNotif.alpha = if (notifOk) 0.6f else 1f

        btnBattery.text = if (batteryOk) "বন্ধ করা হয়েছে ✓" else "বন্ধ করুন"
        btnBattery.isEnabled = !batteryOk
        btnBattery.alpha = if (batteryOk) 0.6f else 1f

        btnContinue.isEnabled = storageOk
        btnContinue.alpha = if (storageOk) 1f else 0.5f
    }

    private fun toast(message: String) {
        Toast.makeText(this, message, Toast.LENGTH_SHORT).show()
    }

    /**
     * Bridge exposed to the embedded dashboard as window.MTBackupNative.
     * Runs on the WebView JavaBridge thread (not the UI thread).
     */
    inner class NativeBridge {
        @JavascriptInterface
        fun platform(): String = "android"

        /** Renders page 1 of a local PDF as a JPEG data URL for gallery thumbnails. */
        @JavascriptInterface
        fun pdfThumb(path: String, widthPx: Int): String {
            return try {
                val file = File(path)
                if (!file.exists() || !file.canRead()) return ""
                val target = if (widthPx in 120..1024) widthPx else 420
                val pfd = ParcelFileDescriptor.open(file, ParcelFileDescriptor.MODE_READ_ONLY)
                try {
                    val renderer = PdfRenderer(pfd)
                    try {
                        if (renderer.pageCount <= 0) return ""
                        val page = renderer.openPage(0)
                        try {
                            val w = target
                            val h = maxOf(1, (w.toFloat() * page.height / page.width).toInt())
                            val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
                            bmp.eraseColor(Color.WHITE)
                            page.render(bmp, null, null, PdfRenderer.Page.RENDER_MODE_FOR_DISPLAY)
                            val out = ByteArrayOutputStream()
                            bmp.compress(Bitmap.CompressFormat.JPEG, 80, out)
                            bmp.recycle()
                            "data:image/jpeg;base64," + Base64.encodeToString(out.toByteArray(), Base64.NO_WRAP)
                        } finally {
                            page.close()
                        }
                    } finally {
                        renderer.close()
                    }
                } finally {
                    pfd.close()
                }
            } catch (e: Throwable) {
                Log.w(EngineService.TAG, "pdfThumb failed: ${e.message}")
                ""
            }
        }

        /** Opens a local file with the appropriate system app via FileProvider. */
        @JavascriptInterface
        fun openFile(path: String, name: String, mime: String): Boolean {
            return try {
                val file = File(path)
                if (!file.exists() || !file.canRead()) return false
                val uri = FileProvider.getUriForFile(this@MainActivity, "$packageName.fileprovider", file)
                val type = when {
                    !mime.isNullOrBlank() && mime != "application/octet-stream" -> mime
                    else -> MimeTypeMap.getSingleton().getMimeTypeFromExtension(file.extension.lowercase()) ?: "*/*"
                }
                val intent = Intent(Intent.ACTION_VIEW).apply {
                    setDataAndType(uri, type)
                    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                startActivity(Intent.createChooser(intent, name).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK))
                true
            } catch (e: Exception) {
                Log.w(EngineService.TAG, "openFile failed: ${e.message}")
                false
            }
        }
    }
}
