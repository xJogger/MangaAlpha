package io.github.xjogger.fakekomga115.shell;

import android.content.Context;

import java.io.File;
import java.util.ArrayList;
import java.util.List;

import mobile.Instance;
import mobile.Mobile;

public final class StandardDiagnosticsLog {
    private StandardDiagnosticsLog() {}

    public static String buildExportText(Context context, Instance instance) {
        StringBuilder sb = new StringBuilder();
        DiagnosticsLog.appendDeviceHeader(sb);

        boolean local = new AppBootstrapPrefs(context).mode() == AppBootstrapPrefs.Mode.LOCAL;
        String coreReport = null;
        if (local && instance != null) {
            try {
                coreReport = instance.exportDiagnostics();
            } catch (Throwable ignored) {}
        }
        if (local && coreReport == null) {
            try {
                coreReport = Mobile.exportDiagnosticsFromDir(DiagnosticsLog.dataDir(context).getAbsolutePath());
            } catch (Throwable ignored) {}
        }
        if (coreReport != null && !coreReport.isEmpty()) {
            sb.append('\n').append(coreReport);
            return sb.toString();
        }

        // Pure-Java fallback when Go runtime is unavailable (e.g. startup/LinkageError).
        File dir = DiagnosticsLog.diagDir(context);
        List<String> coreLines = new ArrayList<>();
        if (local) {
            DiagnosticsLog.readTail(new File(dir, "events.jsonl.1"), coreLines, 200);
            DiagnosticsLog.readTail(new File(dir, "events.jsonl"), coreLines, 300);
            sb.append("\n## Core Events (").append(coreLines.size()).append(")\n");
            for (String line : coreLines) sb.append(DiagnosticsLog.sanitize(line)).append('\n');
        }
        List<String> androidLines = new ArrayList<>();
        DiagnosticsLog.readTail(new File(dir, "android-events.jsonl"), androidLines, 300);
        sb.append("\n## Android Native Events (").append(androidLines.size()).append(")\n");
        for (String line : androidLines) {
            sb.append(DiagnosticsLog.sanitize(line)).append('\n');
        }
        return sb.toString();
    }

    public static void clearAll(Context context, Instance instance) {
        boolean local = new AppBootstrapPrefs(context).mode() == AppBootstrapPrefs.Mode.LOCAL;
        if (local && instance != null) {
            try { instance.clearDiagnostics(); } catch (Throwable ignored) {}
        }
        synchronized (DiagnosticsLog.LOCK) {
            File dir = DiagnosticsLog.diagDir(context);
            String[] names = local
                    ? new String[] { "events.jsonl", "events.jsonl.1", "android-events.jsonl", "android-events.jsonl.1" }
                    : new String[] { "android-events.jsonl", "android-events.jsonl.1" };
            for (String n : names) {
                File f = new File(dir, n);
                if (f.exists()) f.delete();
            }
        }
    }
}
