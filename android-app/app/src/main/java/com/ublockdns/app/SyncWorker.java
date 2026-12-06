package com.ublockdns.app;

import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Build;
import android.util.Log;

import androidx.annotation.NonNull;
import androidx.core.app.NotificationCompat;
import androidx.core.content.ContextCompat;
import androidx.work.Worker;
import androidx.work.WorkerParameters;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.URL;

import mobile.Mobile;

public class SyncWorker extends Worker {
    private static final String TAG = "SyncWorker";
    private static final String CHANNEL_ID = "update_channel";

    public SyncWorker(@NonNull Context context, @NonNull WorkerParameters workerParams) {
        super(context, workerParams);
    }

    @NonNull
    @Override
    public Result doWork() {
        BackendLease.acquire(getApplicationContext(), BackendLease.HOLDER_SYNC, null);
        try {
            // Trigger the Gomobile blocklist sync
            Mobile.syncMaster();

            // Check for app updates
            checkForUpdates();

            return Result.success();
        } finally {
            BackendLease.release(BackendLease.HOLDER_SYNC);
        }
    }

    private void checkForUpdates() {
        HttpURLConnection conn = null;
        try {
            URL url = new URL("https://api.github.com/repos/sarveshinsight/ublockdns-local-android/releases/latest");
            conn = (HttpURLConnection) url.openConnection();
            conn.setRequestMethod("GET");
            conn.setConnectTimeout(10000);
            conn.setReadTimeout(10000);
            conn.setRequestProperty("Accept", "application/vnd.github+json");
            conn.setRequestProperty("User-Agent", "UblockDNS-Updater/" + BuildConfig.VERSION_NAME);

            if (conn.getResponseCode() == HttpURLConnection.HTTP_OK) {
                StringBuilder response = new StringBuilder();
                try (BufferedReader reader = new BufferedReader(new InputStreamReader(conn.getInputStream()))) {
                    String line;
                    while ((line = reader.readLine()) != null) {
                        response.append(line);
                    }
                }

                JSONObject release = new JSONObject(response.toString());
                String latestVer = release.optString("tag_name", "").replaceFirst("^v", "");
                String currentVer = BuildConfig.VERSION_NAME.replaceFirst("^v", "");

                if (!latestVer.isEmpty() && isNewerVersion(currentVer, latestVer)) {
                    sendUpdateNotification(latestVer);
                }
            }
        } catch (Exception e) {
            Log.w(TAG, "Update check failed", e);
        } finally {
            if (conn != null) {
                conn.disconnect();
            }
        }
    }

    private boolean isNewerVersion(String current, String latest) {
        String[] cParts = current.split("\\.");
        String[] lParts = latest.split("\\.");
        int maxLen = Math.max(cParts.length, lParts.length);

        for (int i = 0; i < maxLen; i++) {
            int c = i < cParts.length ? parseVersionPart(cParts[i]) : 0;
            int l = i < lParts.length ? parseVersionPart(lParts[i]) : 0;
            if (l > c) return true;
            if (l < c) return false;
        }
        return false;
    }

    private int parseVersionPart(String part) {
        if (part == null) {
            return 0;
        }
        String digits = part.replaceAll("[^0-9].*$", "");
        if (digits.isEmpty()) {
            return 0;
        }
        try {
            return Integer.parseInt(digits);
        } catch (NumberFormatException e) {
            return 0;
        }
    }

    private void sendUpdateNotification(String version) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
                ContextCompat.checkSelfPermission(getApplicationContext(), android.Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            return;
        }

        NotificationManager notificationManager = (NotificationManager) getApplicationContext().getSystemService(Context.NOTIFICATION_SERVICE);
        if (notificationManager == null) {
            return;
        }

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel channel = new NotificationChannel(CHANNEL_ID, "App Updates", NotificationManager.IMPORTANCE_DEFAULT);
            notificationManager.createNotificationChannel(channel);
        }

        Intent intent = new Intent(getApplicationContext(), MainActivity.class);
        intent.setFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_CLEAR_TASK);
        PendingIntent pendingIntent = PendingIntent.getActivity(getApplicationContext(), 0, intent, PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);

        NotificationCompat.Builder builder = new NotificationCompat.Builder(getApplicationContext(), CHANNEL_ID)
                .setSmallIcon(android.R.drawable.ic_popup_sync)
                .setContentTitle("UblockDNS Update Available")
                .setContentText("Version " + version + " is available to download.")
                .setPriority(NotificationCompat.PRIORITY_DEFAULT)
                .setContentIntent(pendingIntent)
                .setAutoCancel(true);

        notificationManager.notify(2001, builder.build());
    }
}
