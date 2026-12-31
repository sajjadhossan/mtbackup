package com.sajjadhossan.mtbackup

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Build
import android.os.IBinder
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.content.ContextCompat
import androidx.core.content.edit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import org.json.JSONObject
import java.io.BufferedReader
import java.io.File
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.HttpURLConnection
import java.net.URL

/**
 * Runs the bundled Go engine (packaged as jniLibs/arm64-v8a/libmtbackup.so) as a
 * child process, keeps it alive, forwards network state and publishes the local
 * dashboard URL for the WebView.
 */
class EngineService : Service() {

    companion object {
        const val TAG = "MTBackupEngine"
        const val ACTION_ENGINE_READY = "com.sajjadhossan.mtbackup.ENGINE_READY"
        const val ACTION_ENGINE_ERROR = "com.sajjadhossan.mtbackup.ENGINE_ERROR"
        const val CHANNEL_ID = "mtbackup_engine"
        const val NOTIF_ID = 1001
        private const val PREFS = "mtbackup"

        @Volatile
        var running = false

        fun start(context: Context) {
            try {
                ContextCompat.startForegroundService(context, Intent(context, EngineService::class.java))
            } catch (e: Exception) {
                Log.e(TAG, "start failed", e)
            }
        }

        fun stop(context: Context) {
            try {
                context.stopService(Intent(context, EngineService::class.java))
            } catch (e: Exception) {
                Log.e(TAG, "stop failed", e)
            }
        }
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val prefs by lazy { getSharedPreferences(PREFS, Context.MODE_PRIVATE) }

    @Volatile
    private var process: Process? = null

    @Volatile
    private var engineUrl: String? = null

    @Volatile
    private var engineToken: String = ""

    @Volatile
    private var stopping = false

    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        createChannel()
        running = true
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        startForegroundCompat()
        if (!superviseJob.isActive) {
            stopping = false
            registerNetwork()
            superviseJob = scope.launch { supervise() }
        }
        return START_STICKY
    }

    private var superviseJob: Job = Job().apply { cancel() }

    private fun createChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val nm = getSystemService(NotificationManager::class.java)
            val channel = NotificationChannel(
                CHANNEL_ID,
                getString(R.string.channel_name),
                NotificationManager.IMPORTANCE_LOW
            ).apply {
                description = getString(R.string.channel_desc)
                setShowBadge(false)
            }
            nm.createNotificationChannel(channel)
        }
    }

    private fun buildNotification(text: String): Notification {
        val open = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle("MTBackup")
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .setPriority(NotificationCompat.PRIORITY_LOW)
            .build()
    }

    private fun startForegroundCompat() {
        val n = buildNotification("স্বয়ংক্রিয় ব্যাকআপ ইঞ্জিন চলছে")
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(NOTIF_ID, n, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            startForeground(NOTIF_ID, n)
        }
    }

    private fun updateNotification(text: String) {
        try {
            val nm = getSystemService(NotificationManager::class.java)
            nm.notify(NOTIF_ID, buildNotification(text))
        } catch (e: Exception) {
            Log.w(TAG, "notify failed", e)
        }
    }

    private fun notifyReady(version: String) {
        try {
            sendBroadcast(Intent(ACTION_ENGINE_READY).setPackage(packageName))
        } catch (e: Exception) {
            Log.w(TAG, "broadcast ready failed", e)
        }
        updateNotification("ব্যাকআপ ইঞ্জিন সক্রিয়" + if (version.isNotBlank()) " — v$version" else "")
    }

    private fun notifyError(message: String) {
        updateNotification(message)
        try {
            sendBroadcast(Intent(ACTION_ENGINE_ERROR).setPackage(packageName).putExtra("message", message))
        } catch (e: Exception) {
            Log.w(TAG, "broadcast error failed", e)
        }
    }

    private suspend fun supervise() {
        var failures = 0
        while (scope.isActive && !stopping) {
            var errorDetail: String? = null
            try {
                runEngineOnce()
            } catch (e: Exception) {
                errorDetail = e.message ?: e.javaClass.simpleName
                if (!stopping) Log.e(TAG, "engine run failed", e)
            }
            clearRuntime()
            if (stopping || !scope.isActive) break
            failures++
            val waitMs = minOf(30_000L, 1500L * failures)
            val suffix = if (errorDetail.isNullOrBlank()) "" else " — $errorDetail"
            notifyError("ইঞ্জিন চালু করা যায়নি$suffix (${waitMs / 1000} সেকেন্ডে আবার চেষ্টা হবে)")
            delay(waitMs)
        }
    }

    private fun clearRuntime() {
        engineUrl = null
        engineToken = ""
        prefs.edit {
            remove("engine_url")
            remove("engine_token")
        }
    }

    private fun runEngineOnce() {
        val binary = File(applicationInfo.nativeLibraryDir, "libmtbackup.so")
        if (!binary.exists()) {
            throw IllegalStateException("ইঞ্জিন বাইনারি পাওয়া যায়নি: ${binary.absolutePath}")
        }
        val dataDir = File(filesDir, "engine")
        if (!dataDir.exists()) dataDir.mkdirs()

        val deviceName = "${Build.MANUFACTURER} ${Build.MODEL}".trim().take(40).ifBlank { "Android" }
        val dns = currentDns().ifEmpty { "1.1.1.1,8.8.8.8" }

        val cmd = listOf(
            binary.absolutePath,
            "--android",
            "--data-dir", dataDir.absolutePath,
            "--addr", "127.0.0.1:0",
            "--dns", dns,
            "--device-name", deviceName
        )
        Log.i(TAG, "starting engine: ${cmd.joinToString(" ")}")

        val pb = ProcessBuilder(cmd)
        pb.directory(dataDir)
        pb.environment()["HOME"] = filesDir.absolutePath
        pb.redirectErrorStream(true)
        val p = pb.start()
        process = p

        try {
            val out = p.inputStream
            val writer = OutputStreamWriter(p.outputStream)
            writer.close()
            // keep a reference so lint does not complain about an unused local
            val reader = BufferedReader(InputStreamReader(out, Charsets.UTF_8))
            var line: String?
            while (true) {
                line = reader.readLine() ?: break
                if (line.startsWith("MTBACKUP_READY ")) {
                    val json = line.removePrefix("MTBACKUP_READY ").trim()
                    try {
                        val obj = JSONObject(json)
                        val url = obj.optString("url", "")
                        val token = obj.optString("token", "")
                        val version = obj.optString("version", "")
                        if (url.isNotEmpty()) {
                            engineUrl = url
                            engineToken = token
                            prefs.edit {
                                putString("engine_url", url)
                                putString("engine_token", token)
                                putString("engine_version", version)
                            }
                            Log.i(TAG, "engine ready at $url (v$version)")
                            notifyReady(version)
                            refreshNetwork()
                        }
                    } catch (e: Exception) {
                        Log.e(TAG, "bad ready line: $line", e)
                    }
                } else {
                    Log.i(TAG, line)
                }
            }
            val code = p.waitFor()
            Log.i(TAG, "engine exited with code $code")
        } finally {
            if (process === p) process = null
        }
    }

    private fun currentDns(): String {
        return try {
            val cm = getSystemService(ConnectivityManager::class.java)
            val network = cm.activeNetwork ?: return ""
            val lp: LinkProperties = cm.getLinkProperties(network) ?: return ""
            lp.dnsServers.mapNotNull { it.hostAddress }
                .filter { it.isNotEmpty() && !it.contains(":") && !it.contains("%") }
                .distinct()
                .joinToString(",")
        } catch (e: Exception) {
            ""
        }
    }

    private fun registerNetwork() {
        try {
            val cm = getSystemService(ConnectivityManager::class.java)
            val cb = object : ConnectivityManager.NetworkCallback() {
                override fun onAvailable(network: Network) {
                    refreshNetwork()
                }

                override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) {
                    refreshNetwork()
                }

                override fun onLost(network: Network) {
                    refreshNetwork()
                }
            }
            cm.registerDefaultNetworkCallback(cb)
            networkCallback = cb
            refreshNetwork()
        } catch (e: Exception) {
            Log.w(TAG, "network callback registration failed", e)
        }
    }

    private fun isWifiActive(): Boolean {
        return try {
            val cm = getSystemService(ConnectivityManager::class.java)
            val network = cm.activeNetwork ?: return false
            val caps = cm.getNetworkCapabilities(network) ?: return false
            caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) ||
                caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET)
        } catch (e: Exception) {
            false
        }
    }

    private fun refreshNetwork() {
        val wifi = isWifiActive()
        val url = engineUrl ?: return
        val token = engineToken
        scope.launch {
            postNetState(url, token, wifi)
        }
    }

    private fun postNetState(baseUrl: String, token: String, wifi: Boolean) {
        var conn: HttpURLConnection? = null
        try {
            conn = (URL("$baseUrl/api/netstate").openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                connectTimeout = 2500
                readTimeout = 2500
                doOutput = true
                setRequestProperty("Content-Type", "application/json")
                if (token.isNotEmpty()) setRequestProperty("X-Token", token)
            }
            val body = if (wifi) "{\"wifi\":true}" else "{\"wifi\":false}"
            conn.outputStream.use { it.write(body.toByteArray(Charsets.UTF_8)) }
            val code = conn.responseCode
            if (code != 200) Log.w(TAG, "netstate HTTP $code")
        } catch (e: Exception) {
            Log.w(TAG, "netstate post failed: ${e.message}")
        } finally {
            conn?.disconnect()
        }
    }

    override fun onDestroy() {
        stopping = true
        try {
            networkCallback?.let { cb ->
                val cm = getSystemService(ConnectivityManager::class.java)
                cm.unregisterNetworkCallback(cb)
            }
        } catch (e: Exception) {
            // ignore
        }
        networkCallback = null
        try {
            process?.let { p ->
                p.destroy()
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    p.destroyForcibly()
                }
            }
        } catch (e: Exception) {
            // ignore
        }
        process = null
        scope.cancel()
        clearRuntime()
        running = false
        super.onDestroy()
    }
}
