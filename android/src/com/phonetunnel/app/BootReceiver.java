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
        try {
            SharedPreferences prefs = context.getSharedPreferences(TunnelStats.PREFS_NAME, Context.MODE_PRIVATE);
            boolean autoStart = prefs.getBoolean(TunnelStats.KEY_AUTO_START, true);
            boolean wasRunning = prefs.getBoolean(TunnelStats.KEY_RUNNING_DESIRED, true);
            if (!autoStart || !wasRunning) {
                return;
            }
            Intent svc = new Intent(context, TunnelService.class);
            svc.setAction(TunnelService.ACTION_START);
            context.startForegroundService(svc);
            Log.i(TAG, "Started TunnelService on: " + action);
        } catch (Exception e) {
            Log.w(TAG, "Could not start TunnelService on " + action + ": " + e.getMessage());
        }
    }
}
