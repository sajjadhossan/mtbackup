package com.sajjadhossan.mtbackup

import android.Manifest
import android.annotation.SuppressLint
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import android.provider.Settings
import android.view.View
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
import androidx.core.content.edit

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
}
