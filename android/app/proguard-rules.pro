# Keep app classes (WebView bridge, services, receivers).
-keep class com.sajjadhossan.mtbackup.** { *; }

# Methods exposed to the embedded dashboard via @JavascriptInterface.
-keepclassmembers class * {
    @android.webkit.JavascriptInterface <methods>;
}

# FileProvider used to open backed-up documents in other apps.
-keep class androidx.core.content.FileProvider { *; }
