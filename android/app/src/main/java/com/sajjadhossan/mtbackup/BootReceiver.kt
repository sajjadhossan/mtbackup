package com.sajjadhossan.mtbackup

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val action = intent.action ?: return
        if (action == Intent.ACTION_BOOT_COMPLETED || action == Intent.ACTION_MY_PACKAGE_REPLACED) {
            val prefs = context.getSharedPreferences("mtbackup", Context.MODE_PRIVATE)
            if (prefs.getBoolean("onboarded", false)) {
                Log.i(EngineService.TAG, "restarting engine after $action")
                EngineService.start(context)
            }
        }
    }
}
