package com.ublockdns.app;

import android.content.Context;

import mobile.Mobile;

/**
 * Reference-counts active Android components sharing the embedded Go backend so
 * MainActivity teardown never halts background SyncWorker or active VPN service.
 */
final class BackendLease {
    static final int HOLDER_UI = 1;
    static final int HOLDER_VPN = 2;
    static final int HOLDER_SYNC = 4;

    private static final Object LOCK = new Object();
    private static int activeMask = 0;

    private BackendLease() {
    }

    static void acquire(Context context, int holder, String sessionToken) {
        String dataDir = context.getApplicationContext().getFilesDir().getAbsolutePath();
        synchronized (LOCK) {
            activeMask |= holder;
            if (sessionToken != null && !sessionToken.trim().isEmpty()) {
                Mobile.startWithToken(dataDir, sessionToken);
            } else {
                Mobile.start(dataDir);
            }
        }
    }

    static void release(int holder) {
        synchronized (LOCK) {
            int previousMask = activeMask;
            activeMask &= ~holder;
            if (previousMask != 0 && activeMask == 0) {
                Mobile.stop();
            }
        }
    }
}
