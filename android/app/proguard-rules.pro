-keep class tachiyomi.decoder.** { *; }
-keep class com.davemorrissey.labs.subscaleview.** { *; }

# Preserve gomobile JNI bridge classes and Java-to-Go callback interfaces (standard flavor)
-keep class go.** { *; }
-keep class mobile.** { *; }
-keep class * implements mobile.DocumentBackend { *; }
-keep class * implements mobile.UpdateProgressCallback { *; }

# Preserve WebView @JavascriptInterface bridges (standard flavor)
-keepattributes JavascriptInterface
-keepclassmembers class * {
    @android.webkit.JavascriptInterface <methods>;
}
-keep class io.github.xjogger.fakekomga115.MainActivity$AndroidBridge {
    @android.webkit.JavascriptInterface <methods>;
}
-keep class io.github.xjogger.fakekomga115.MainActivity$MangaAlphaAndroid {
    @android.webkit.JavascriptInterface <methods>;
}

# Optional vendor e-ink reflection targets
-dontwarn android.eink.**
-dontwarn android.onyx.**
-dontwarn com.onyx.**
-dontwarn com.ntx.**
-dontwarn com.hanvon.**
-dontwarn com.rockchip.**

# Preserve JNI native entrypoints for libmangaresample.so
-keep class io.github.xjogger.fakekomga115.reader.viewer.PageResampler {
    native <methods>;
}
-keep class io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut {
    native <methods>;
}
-keep class io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut$Companion {
    native <methods>;
}
-keep class io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative {
    native <methods>;
}

# Preserve Conscrypt / NetworkSecurityConfig 3-arg reflective TLS verification overload
-keepclassmembers class io.github.xjogger.fakekomga115.shell.CompositeX509TrustManager {
    public java.util.List checkServerTrusted(java.security.cert.X509Certificate[], java.lang.String, java.lang.String);
}
