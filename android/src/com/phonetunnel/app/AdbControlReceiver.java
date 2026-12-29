package com.phonetunnel.app;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.util.Log;

/**
 * ADB-only control entry point guarded by android.permission.DUMP (only held by shell/system).
 * Allows Mac daemon over USB to wake TunnelService and sync token without exporting TunnelService
 * to arbitrary third-party apps.
 */
public final class AdbControlReceiver extends BroadcastReceiver {
    private static final String TAG = "PhoneTunnel.AdbCtrl";
    public static final String ACTION_ADB_START = "com.phonetunnel.app.ADB_START";
    public static final String ACTION_ADB_STOP = "com.phonetunnel.app.ADB_STOP";

    @Override
    public void onReceive(Context context, Intent intent) {
        if (intent == null) return;
        String action = intent.getAction();
        try {
            Intent svc = new Intent(context, TunnelService.class);
            if (ACTION_ADB_STOP.equals(action)) {
                svc.setAction(TunnelService.ACTION_STOP);
                context.startService(svc);
            } else if (ACTION_ADB_START.equals(action)) {
                svc.setAction(TunnelService.ACTION_START);
                String tok = intent.getStringExtra(TunnelService.EXTRA_TOKEN);
                if (tok != null && !tok.trim().isEmpty()) {
                    svc.putExtra(TunnelService.EXTRA_TOKEN, tok.trim());
                }
                context.startForegroundService(svc);
            }
        } catch (Exception e) {
            Log.w(TAG, "AdbControlReceiver error: " + e.getMessage());
        }
    }
}
