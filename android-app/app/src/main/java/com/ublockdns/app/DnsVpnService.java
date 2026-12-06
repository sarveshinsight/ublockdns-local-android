package com.ublockdns.app;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Intent;
import android.content.pm.ServiceInfo;
import android.net.VpnService;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.os.ParcelFileDescriptor;
import android.os.SystemClock;
import android.util.Log;

import androidx.core.app.NotificationCompat;

import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.util.concurrent.atomic.AtomicBoolean;

import mobile.Mobile;

public class DnsVpnService extends VpnService {
    private static final String TAG = "DnsVpnService";

    private VpnWorker mWorker;
    private Thread mThread;
    private Handler mHandler;
    private Runnable mNotificationUpdater;

    private static DnsVpnService sInstance;
    private static volatile long startTimeElapsedMs = 0L;
    public static final AtomicBoolean isRunning = new AtomicBoolean(false);

    public static long getStartTimeElapsedMs() {
        return startTimeElapsedMs;
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        Log.i(TAG, "onStartCommand called");
        if (intent != null && "ACTION_DISCONNECT".equals(intent.getAction())) {
            disconnect();
            return START_NOT_STICKY;
        }

        sInstance = this;
        BackendLease.acquire(this, BackendLease.HOLDER_VPN, null);
        isRunning.set(true);
        if (startTimeElapsedMs == 0L) {
            startTimeElapsedMs = SystemClock.elapsedRealtime();
        }
        Mobile.setVpnRunning(true);

        createNotificationChannel();
        updateNotification();

        if (mHandler == null) {
            mHandler = new Handler(Looper.getMainLooper());
            mNotificationUpdater = new Runnable() {
                @Override
                public void run() {
                    updateNotification();
                    if (isRunning.get()) {
                        mHandler.postDelayed(this, 5 * 60 * 1000);
                    }
                }
            };
            mHandler.postDelayed(mNotificationUpdater, 5 * 60 * 1000);
        }

        stopActiveWorker();

        mWorker = new VpnWorker();
        mThread = new Thread(mWorker, "DnsVpnThread");
        mThread.start();

        return START_STICKY;
    }

    private void updateNotification() {
        Intent activityIntent = new Intent(this, MainActivity.class);
        PendingIntent pendingIntent = PendingIntent.getActivity(this, 0, activityIntent, PendingIntent.FLAG_IMMUTABLE);

        Intent disconnectIntent = new Intent(this, DnsVpnService.class);
        disconnectIntent.setAction("ACTION_DISCONNECT");
        PendingIntent pDisconnectIntent = PendingIntent.getService(this, 0, disconnectIntent, PendingIntent.FLAG_IMMUTABLE);

        String notifText = Mobile.getNotificationText();

        Notification notification = new NotificationCompat.Builder(this, "VPN_CHANNEL_ID")
                .setContentTitle("UblockDNS Protection")
                .setContentText(notifText)
                .setStyle(new NotificationCompat.BigTextStyle().bigText(notifText))
                .setSmallIcon(R.mipmap.ic_launcher)
                .setContentIntent(pendingIntent)
                .addAction(android.R.drawable.ic_menu_close_clear_cancel, "Disconnect", pDisconnectIntent)
                .setOnlyAlertOnce(true)
                .build();

        NotificationManager manager = getSystemService(NotificationManager.class);
        if (manager != null) {
            manager.notify(1, notification);
        }

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(1, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(1, notification);
        }
    }

    private void createNotificationChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel serviceChannel = new NotificationChannel(
                    "VPN_CHANNEL_ID",
                    "VPN Service Channel",
                    NotificationManager.IMPORTANCE_LOW
            );
            NotificationManager manager = getSystemService(NotificationManager.class);
            if (manager != null) {
                manager.createNotificationChannel(serviceChannel);
            }
        }
    }

    private void stopActiveWorker() {
        if (mWorker != null) {
            mWorker.stop();
        }
        if (mThread != null) {
            mThread.interrupt();
            try {
                mThread.join(2000);
            } catch (InterruptedException e) {
                Log.w(TAG, "Interrupted while joining old thread");
            }
            mThread = null;
        }
        mWorker = null;
    }

    /**
     * Cleanly tears down the VPN tunnel.
     */
    public void disconnect() {
        Log.i(TAG, "disconnect() called");
        isRunning.set(false);
        startTimeElapsedMs = 0L;
        Mobile.setVpnRunning(false);

        if (mHandler != null && mNotificationUpdater != null) {
            mHandler.removeCallbacks(mNotificationUpdater);
            mHandler = null;
        }

        stopActiveWorker();

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.N) {
            stopForeground(STOP_FOREGROUND_REMOVE);
        } else {
            stopForeground(true);
        }
        BackendLease.release(BackendLease.HOLDER_VPN);
        stopSelf();
        sInstance = null;
    }

    /**
     * Static helper — callable from MainActivity without needing an intent.
     */
    public static void requestDisconnect() {
        Log.i(TAG, "requestDisconnect() called, sInstance=" + sInstance);
        isRunning.set(false);
        startTimeElapsedMs = 0L;
        Mobile.setVpnRunning(false);
        if (sInstance != null) {
            sInstance.disconnect();
        }
    }

    @Override
    public void onDestroy() {
        Log.i(TAG, "onDestroy() called");
        isRunning.set(false);
        startTimeElapsedMs = 0L;
        Mobile.setVpnRunning(false);
        if (mHandler != null && mNotificationUpdater != null) {
            mHandler.removeCallbacks(mNotificationUpdater);
            mHandler = null;
        }
        stopActiveWorker();
        BackendLease.release(BackendLease.HOLDER_VPN);
        sInstance = null;
        super.onDestroy();
    }

    @Override
    public void onRevoke() {
        Log.i(TAG, "onRevoke() called");
        disconnect();
    }

    private class VpnWorker implements Runnable {
        private ParcelFileDescriptor mLocalInterface;
        private volatile boolean mStopping = false;

        public void stop() {
            mStopping = true;
            if (mLocalInterface != null) {
                try {
                    mLocalInterface.close();
                } catch (IOException e) {
                    Log.e(TAG, "Error closing local interface", e);
                }
            }
        }

        @Override
        public void run() {
            try {
                mLocalInterface = configure();
                if (mLocalInterface == null) {
                    Log.e(TAG, "Failed to establish VPN interface");
                    if (mWorker == this) {
                        isRunning.set(false);
                        startTimeElapsedMs = 0L;
                        Mobile.setVpnRunning(false);
                    }
                    return;
                }

                FileInputStream in = new FileInputStream(mLocalInterface.getFileDescriptor());
                FileOutputStream out = new FileOutputStream(mLocalInterface.getFileDescriptor());

                byte[] packet = new byte[2048];

                while (!Thread.currentThread().isInterrupted() && !mStopping) {
                    int length = in.read(packet);
                    if (length > 0) {
                        byte[] responseBytes = Mobile.processPacket(packet, length);

                        if (responseBytes != null && responseBytes.length > 0) {
                            out.write(responseBytes);
                        }
                    } else if (length < 0) {
                        break;
                    }
                }
            } catch (Exception e) {
                if (!mStopping) {
                    Log.e(TAG, "VPN loop error", e);
                }
            } finally {
                final boolean wasStopping = mStopping;
                stop();
                if (mWorker == this && !wasStopping) {
                    isRunning.set(false);
                    startTimeElapsedMs = 0L;
                    Mobile.setVpnRunning(false);
                    BackendLease.release(BackendLease.HOLDER_VPN);
                    stopSelf();
                }
            }
        }

        private ParcelFileDescriptor configure() {
            try {
                Builder builder = new Builder();
                builder.setSession("UblockDNS")
                        .addAddress("10.0.0.2", 24)
                        .addDnsServer("10.0.0.1")
                        .addRoute("10.0.0.1", 32)
                        .addAddress("fd00:7562:6c6f::2", 120)
                        .addDnsServer("fd00:7562:6c6f::1")
                        .addRoute("fd00:7562:6c6f::1", 128)
                        .setBlocking(true);

                return builder.establish();
            } catch (Exception e) {
                Log.e(TAG, "Failed to configure VPN", e);
                return null;
            }
        }
    }
}
