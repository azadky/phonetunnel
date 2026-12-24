package com.phonetunnel.app;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.util.Log;

public final class BootReceiver extends BroadcastReceiver {
    private static final String TAG = "PhoneTunnel.Boot";

    @Override
    public void onReceive(Context context, Intent intent) {
        String action = intent != null ? intent.getAction() : "";
        SharedPreferences prefs = context.getSharedPreferences(TunnelStats.PREFS_NAME, Context.MODE_PRIVATE);
        boolean autoStart = prefs.getBoolean(TunnelStats.KEY_AUTO_START, true);
        boolean wasRunning = prefs.getBoolean(TunnelStats.KEY_RUNNING_DESIRED, true);

        boolean shouldStart = false;
        if (TunnelService.ACTION_RESTART_BROADCAST.equals(action)
                || TunnelService.ACTION_KEEPALIVE_BROADCAST.equals(action)) {
            shouldStart = wasRunning;
        } else if ("android.net.wifi.WIFI_AP_STATE_CHANGED".equals(action)
                || "android.net.conn.TETHER_STATE_CHANGED".equals(action)) {
            // Wake tunnel automatically whenever Hotspot is enabled
            shouldStart = autoStart && wasRunning;
        } else {
            // BOOT_COMPLETED, LOCKED_BOOT_COMPLETED, MY_PACKAGE_REPLACED
            shouldStart = autoStart && wasRunning;
        }

        if (!shouldStart) {
            return;
        }

        try {
            Intent svc = new Intent(context, TunnelService.class);
            svc.setAction(TunnelService.ACTION_START);
            context.startForegroundService(svc);
            Log.i(TAG, "Ensured TunnelService running on event: " + action);
        } catch (Exception e) {
            Log.w(TAG, "Could not start TunnelService on " + action + ": " + e.getMessage());
        }
    }
}
