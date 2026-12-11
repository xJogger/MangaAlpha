package io.github.xjogger.fakekomga115.shell;

import android.app.Activity;

/** Register a launcher when the native reader Activity is available. */
public interface NativeReaderLauncher {
    boolean launch(Activity host, int requestCode, ReaderLaunchInterceptor.Request request);
}
