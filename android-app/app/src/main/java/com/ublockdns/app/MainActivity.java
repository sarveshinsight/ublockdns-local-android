package com.ublockdns.app;

import android.app.Activity;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.net.VpnService;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.SystemClock;
import android.util.Log;
import android.webkit.CookieManager;
import android.webkit.JavascriptInterface;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Toast;

import androidx.appcompat.app.AppCompatActivity;
import androidx.core.app.ActivityCompat;
import androidx.core.content.ContextCompat;
import androidx.core.content.FileProvider;
import androidx.core.splashscreen.SplashScreen;
import androidx.work.Constraints;
import androidx.work.NetworkType;
import androidx.work.PeriodicWorkRequest;
import androidx.work.WorkManager;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.security.SecureRandom;
import java.util.Locale;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;

import org.json.JSONObject;

import mobile.Mobile;

public class MainActivity extends AppCompatActivity {
    private static final String TAG = "MainActivity";
    private static final int VPN_REQUEST_CODE = 1001;
    private static final String DASHBOARD_URL = "http://127.0.0.1:8080";
    private static final String HEALTH_URL = "http://127.0.0.1:8080/api/health";
    private static final String RELEASE_DOWNLOAD_PREFIX = "https://github.com/sarveshinsight/ublockdns-local-android/releases/download/";
    private static final long MAX_APK_BYTES = 200L * 1024L * 1024L;

    private WebView webView;
    private ExecutorService backendExecutor;
    private String sessionToken;
    private static final AtomicBoolean updateDownloadInProgress = new AtomicBoolean(false);

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        SplashScreen.installSplashScreen(this);
        super.onCreate(savedInstanceState);

        // Hide ActionBar
        if (getSupportActionBar() != null) {
            getSupportActionBar().hide();
        }

        // Request Notification Permission
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            if (ContextCompat.checkSelfPermission(this, android.Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
                ActivityCompat.requestPermissions(this, new String[]{android.Manifest.permission.POST_NOTIFICATIONS}, 101);
            }
        }

        sessionToken = generateSessionToken();

        webView = new WebView(this);
        setContentView(webView);

        WebSettings webSettings = webView.getSettings();
        webSettings.setJavaScriptEnabled(true);
        webSettings.setDomStorageEnabled(true);
        webSettings.setAllowFileAccess(false);
        webSettings.setAllowContentAccess(false);

        webView.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                return !isAllowedLocalUri(request != null ? request.getUrl() : null);
            }

            @SuppressWarnings("deprecation")
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, String url) {
                if (url == null) {
                    return true;
                }
                return !isAllowedLocalUri(Uri.parse(url));
            }
        });
        webView.setWebChromeClient(new WebChromeClient());
        webView.addJavascriptInterface(new WebAppInterface(), "Android");

        // Setup WorkManager for Daily Syncs
        setupDailySync();

        // Start Go backend off the UI thread, wait up to 5s for /api/health, set HttpOnly cookie, then load WebView
        final String token = sessionToken;
        backendExecutor = Executors.newSingleThreadExecutor();
        backendExecutor.execute(new Runnable() {
            @Override
            public void run() {
                BackendLease.acquire(MainActivity.this, BackendLease.HOLDER_UI, token);
                boolean healthy = waitForBackendHealth(5000);

                runOnUiThread(new Runnable() {
                    @Override
                    public void run() {
                        if (isFinishing() || isDestroyed()) {
                            return;
                        }
                        if (!healthy) {
                            Toast.makeText(MainActivity.this, "Local DNS console failed health check.", Toast.LENGTH_LONG).show();
                            if (webView != null) {
                                webView.loadDataWithBaseURL(
                                        DASHBOARD_URL,
                                        "<!doctype html><html><body style='background:#0b0c10;color:#e6e8ef;font-family:sans-serif;padding:24px'><h2>UblockDNS unavailable</h2><p>Local console service did not answer health probe within 5s. Reopen the app to retry.</p></body></html>",
                                        "text/html",
                                        "UTF-8",
                                        null
                                );
                            }
                            return;
                        }
                        CookieManager cookieManager = CookieManager.getInstance();
                        cookieManager.setAcceptCookie(true);
                        cookieManager.setAcceptThirdPartyCookies(webView, false);
                        cookieManager.setCookie(DASHBOARD_URL, "ublock_session=" + token + "; Path=/; HttpOnly; SameSite=Strict");
                        cookieManager.flush();
                        webView.loadUrl(DASHBOARD_URL);
                    }
                });
            }
        });
    }

    private static String generateSessionToken() {
        byte[] bytes = new byte[32];
        new SecureRandom().nextBytes(bytes);
        StringBuilder sb = new StringBuilder(bytes.length * 2);
        for (byte b : bytes) {
            sb.append(String.format(Locale.US, "%02x", b));
        }
        return sb.toString();
    }

    private static boolean isAllowedLocalUri(Uri uri) {
        return uri != null
                && "http".equals(uri.getScheme())
                && "127.0.0.1".equals(uri.getHost())
                && uri.getPort() == 8080;
    }

    private static boolean waitForBackendHealth(long timeoutMs) {
        long deadline = SystemClock.elapsedRealtime() + timeoutMs;
        while (SystemClock.elapsedRealtime() < deadline) {
            HttpURLConnection conn = null;
            try {
                URL url = new URL(HEALTH_URL);
                conn = (HttpURLConnection) url.openConnection();
                conn.setRequestMethod("GET");
                conn.setConnectTimeout(250);
                conn.setReadTimeout(250);
                if (conn.getResponseCode() == HttpURLConnection.HTTP_OK) {
                    return true;
                }
            } catch (Exception ignored) {
                // Backend still initializing
            } finally {
                if (conn != null) {
                    conn.disconnect();
                }
            }
            try {
                Thread.sleep(50);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                return false;
            }
        }
        Log.w(TAG, "Timed out waiting for local API health check");
        return false;
    }

    private void setupDailySync() {
        Constraints constraints = new Constraints.Builder()
                .setRequiredNetworkType(NetworkType.CONNECTED)
                .setRequiresCharging(true)
                .build();

        PeriodicWorkRequest syncRequest = new PeriodicWorkRequest.Builder(SyncWorker.class, 24, TimeUnit.HOURS)
                .setConstraints(constraints)
                .build();

        WorkManager.getInstance(this).enqueue(syncRequest);
    }

    private static boolean isTrustedUpdateUrl(String rawUrl, boolean isRedirect) {
        if (rawUrl == null || rawUrl.trim().isEmpty()) {
            return false;
        }
        if (rawUrl.contains("\\") || rawUrl.contains("\r") || rawUrl.contains("\n") || rawUrl.contains("#")) {
            return false;
        }
        Uri uri = Uri.parse(rawUrl);
        if (!"https".equalsIgnoreCase(uri.getScheme()) || uri.getUserInfo() != null || uri.getFragment() != null) {
            return false;
        }
        int port = uri.getPort();
        if (port != -1 && port != 443) {
            return false;
        }
        String host = uri.getHost();
        if (host == null) {
            return false;
        }
        String encodedPath = uri.getEncodedPath();
        String decodedPath = uri.getPath();
        if (hasPathTraversal(encodedPath) || hasPathTraversal(decodedPath)) {
            return false;
        }
        String lowerHost = host.toLowerCase(Locale.US);
        if ("github.com".equals(lowerHost)) {
            if (uri.getQuery() != null || rawUrl.contains("?")) {
                return false;
            }
            return encodedPath != null && encodedPath.startsWith("/sarveshinsight/ublockdns-local-android/releases/download/");
        }
        if ("objects.githubusercontent.com".equals(lowerHost) || "release-assets.githubusercontent.com".equals(lowerHost)) {
            return isRedirect;
        }
        return false;
    }

    private static boolean hasPathTraversal(String path) {
        if (path == null) {
            return true;
        }
        String lower = path.toLowerCase(Locale.US);
        if (lower.contains("%2e")) {
            return true;
        }
        for (String seg : path.split("/")) {
            if ("..".equals(seg) || ".".equals(seg)) {
                return true;
            }
        }
        return false;
    }

    private void notifyUpdateError(final String message) {
        Log.e(TAG, "Update failed: " + message);
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                Toast.makeText(MainActivity.this, "Update failed: " + message, Toast.LENGTH_LONG).show();
                if (webView != null) {
                    String quotedMsg = JSONObject.quote(message != null ? message : "Download error");
                    webView.evaluateJavascript(
                            "window.dispatchEvent(new CustomEvent('ublockdns-update-error', { detail: " + quotedMsg + " }));",
                            null
                    );
                }
            }
        });
    }

    public class WebAppInterface {
        @JavascriptInterface
        public boolean isVpnRunning() {
            return DnsVpnService.isRunning.get();
        }

        @JavascriptInterface
        public long getVpnUptimeSeconds() {
            if (!DnsVpnService.isRunning.get()) {
                return 0L;
            }
            long startMs = DnsVpnService.getStartTimeElapsedMs();
            if (startMs <= 0L) {
                return 0L;
            }
            long elapsed = SystemClock.elapsedRealtime() - startMs;
            return Math.max(0L, elapsed / 1000L);
        }

        @JavascriptInterface
        public void startVpn() {
            runOnUiThread(new Runnable() {
                @Override
                public void run() {
                    Intent intent = VpnService.prepare(MainActivity.this);
                    if (intent != null) {
                        startActivityForResult(intent, VPN_REQUEST_CODE);
                    } else {
                        onActivityResult(VPN_REQUEST_CODE, Activity.RESULT_OK, null);
                    }
                }
            });
        }

        @JavascriptInterface
        public void stopVpn() {
            runOnUiThread(new Runnable() {
                @Override
                public void run() {
                    DnsVpnService.requestDisconnect();
                    Intent intent = new Intent(MainActivity.this, DnsVpnService.class);
                    stopService(intent);
                }
            });
        }

        @JavascriptInterface
        public String getAppVersion() {
            return BuildConfig.VERSION_NAME;
        }

        @JavascriptInterface
        public void downloadAndInstallUpdate(final String downloadUrl) {
            if (!isTrustedUpdateUrl(downloadUrl, false)) {
                notifyUpdateError("Untrusted update download URL");
                return;
            }
            if (!updateDownloadInProgress.compareAndSet(false, true)) {
                notifyUpdateError("Update download already in progress");
                return;
            }

            new Thread(new Runnable() {
                @Override
                public void run() {
                    File downloadsDir = getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS);
                    if (downloadsDir == null) {
                        updateDownloadInProgress.set(false);
                        notifyUpdateError("Storage unavailable");
                        return;
                    }
                    File tmpFile = new File(downloadsDir, "ublockdns-update.apk.tmp");
                    File finalFile = new File(downloadsDir, "ublockdns-update.apk");

                    HttpURLConnection conn = null;
                    try {
                        String currentUrl = downloadUrl;
                        boolean reachedResponse = false;
                        for (int hops = 0; hops < 5; hops++) {
                            URL url = new URL(currentUrl);
                            conn = (HttpURLConnection) url.openConnection();
                            conn.setRequestMethod("GET");
                            conn.setConnectTimeout(15000);
                            conn.setReadTimeout(30000);
                            conn.setInstanceFollowRedirects(false);
                            conn.connect();

                            int code = conn.getResponseCode();
                            if (code == HttpURLConnection.HTTP_MOVED_PERM
                                    || code == HttpURLConnection.HTTP_MOVED_TEMP
                                    || code == HttpURLConnection.HTTP_SEE_OTHER
                                    || code == 307
                                    || code == 308) {
                                String location = conn.getHeaderField("Location");
                                conn.disconnect();
                                conn = null;
                                if (!isTrustedUpdateUrl(location, true)) {
                                    notifyUpdateError("Redirect to untrusted host blocked");
                                    return;
                                }
                                currentUrl = location;
                                continue;
                            }
                            reachedResponse = true;
                            break;
                        }

                        if (!reachedResponse) {
                            notifyUpdateError("Too many redirects while downloading update");
                            return;
                        }

                        if (conn == null || conn.getResponseCode() != HttpURLConnection.HTTP_OK) {
                            int code = conn != null ? conn.getResponseCode() : 0;
                            notifyUpdateError("Download failed with HTTP " + code);
                            return;
                        }

                        long totalBytes = 0L;
                        try (InputStream is = conn.getInputStream();
                             FileOutputStream fos = new FileOutputStream(tmpFile)) {
                            byte[] buffer = new byte[8192];
                            int len;
                            while ((len = is.read(buffer)) != -1) {
                                totalBytes += len;
                                if (totalBytes > MAX_APK_BYTES) {
                                    throw new IllegalStateException("APK exceeds maximum allowed size");
                                }
                                fos.write(buffer, 0, len);
                            }
                            fos.getFD().sync();
                        }

                        if (totalBytes < 4 || !hasZipMagicHeader(tmpFile)) {
                            throw new IllegalStateException("Downloaded file is not a valid non-empty APK");
                        }

                        if (finalFile.exists() && !finalFile.delete()) {
                            throw new IllegalStateException("Unable to replace previous update APK");
                        }
                        if (!tmpFile.renameTo(finalFile)) {
                            throw new IllegalStateException("Failed to finalize APK file");
                        }

                        Intent intent = new Intent(Intent.ACTION_VIEW);
                        Uri apkUri = FileProvider.getUriForFile(
                                MainActivity.this,
                                getApplicationContext().getPackageName() + ".provider",
                                finalFile
                        );
                        intent.setDataAndType(apkUri, "application/vnd.android.package-archive");
                        intent.setFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                        intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
                        startActivity(intent);
                    } catch (Exception e) {
                        if (tmpFile.exists()) {
                            tmpFile.delete();
                        }
                        notifyUpdateError(e.getMessage() != null ? e.getMessage() : "Download error");
                    } finally {
                        updateDownloadInProgress.set(false);
                        if (conn != null) {
                            conn.disconnect();
                        }
                    }
                }
            }).start();
        }
    }

    private static boolean hasZipMagicHeader(File file) {
        byte[] magic = new byte[4];
        try (FileInputStream fis = new FileInputStream(file)) {
            int n = fis.read(magic);
            return n == 4 && magic[0] == 'P' && magic[1] == 'K' && magic[2] == 0x03 && magic[3] == 0x04;
        } catch (Exception e) {
            return false;
        }
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        if (requestCode == VPN_REQUEST_CODE && resultCode == Activity.RESULT_OK) {
            startService(new Intent(this, DnsVpnService.class));
        }
        super.onActivityResult(requestCode, resultCode, data);
    }

    @Override
    protected void onDestroy() {
        if (backendExecutor != null) {
            backendExecutor.shutdownNow();
        }
        BackendLease.release(BackendLease.HOLDER_UI);
        super.onDestroy();
    }
}
