package com.phonetunnel.app;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;

public final class BootReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context context, Intent intent) {
        SharedPreferences prefs = context.getSharedPreferences(TunnelStats.PREFS_NAME, Context.MODE_PRIVATE);
        boolean autoStart = prefs.getBoolean(TunnelStats.KEY_AUTO_START, true);
        boolean wasRunning = prefs.getBoolean(TunnelStats.KEY_RUNNING_DESIRED, true);
        if (autoStart && wasRunning) {
            Intent svc = new Intent(context, TunnelService.class);
            svc.setAction(TunnelService.ACTION_START);
            context.startForegroundService(svc);
        }
    }
}
