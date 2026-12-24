package com.phonetunnel.app;

import android.app.AlarmManager;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ServiceInfo;
import android.net.wifi.WifiManager;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;
import android.os.SystemClock;
import android.util.Log;

import java.security.SecureRandom;

public final class TunnelService extends Service {
    private static final String TAG = "PhoneTunnel.Service";
    private static final String CHANNEL_ID = "phonetunnel_channel";
    private static final int NOTIF_ID = 10808;
    private static final int REQ_KEEPALIVE = 10820;
    private static final int REQ_RESTART = 10821;
    private static final long KEEPALIVE_INTERVAL_MS = 10 * 60 * 1000L; // 10 min watchdog

    public static final String ACTION_START = "com.phonetunnel.app.START";
    public static final String ACTION_STOP = "com.phonetunnel.app.STOP";
    public static final String ACTION_UPDATE_CONFIG = "com.phonetunnel.app.UPDATE_CONFIG";
    public static final String ACTION_RESTART_BROADCAST = "com.phonetunnel.app.RESTART_TUNNEL";
    public static final String ACTION_KEEPALIVE_BROADCAST = "com.phonetunnel.app.KEEPALIVE";
    public static final String EXTRA_TOKEN = "token";
    public static final String EXTRA_HOTSPOT_NO_AUTH = "hotspot_no_auth";

    private Socks5Server socks5Server;
    private HttpProxyServer httpProxyServer;
    private PowerManager.WakeLock wakeLock;
    private WifiManager.WifiLock wifiLock;
    private volatile boolean userStopped = false;

    public static String getOrCreateToken(Context ctx) {
        SharedPreferences prefs = ctx.getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        String token = prefs.getString(TunnelStats.KEY_TOKEN, null);
        if (token == null || token.trim().isEmpty()) {
            token = generateRandomToken();
            prefs.edit().putString(TunnelStats.KEY_TOKEN, token).commit();
        }
        TunnelStats.currentToken = token;
        return token;
    }

    public static void saveToken(Context ctx, String token) {
        if (token == null || token.trim().isEmpty()) return;
        SharedPreferences prefs = ctx.getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        prefs.edit().putString(TunnelStats.KEY_TOKEN, token.trim()).commit();
        TunnelStats.currentToken = token.trim();
    }

    private static String generateRandomToken() {
        byte[] bytes = new byte[12];
        new SecureRandom().nextBytes(bytes);
        StringBuilder sb = new StringBuilder();
        for (byte b : bytes) {
            sb.append(String.format("%02x", b & 0xFF));
        }
        return sb.toString();
    }

    @Override
    public void onCreate() {
        super.onCreate();
        createNotificationChannel();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        String action = intent != null ? intent.getAction() : ACTION_START;

        if (ACTION_STOP.equals(action)) {
            userStopped = true;
            setRunningDesired(false);
            cancelWatchdogAlarms();
            stopTunnelServers();
            stopForeground(STOP_FOREGROUND_REMOVE);
            stopSelf();
            return START_NOT_STICKY;
        }

        if (ACTION_UPDATE_CONFIG.equals(action) && intent != null) {
            if (intent.hasExtra(EXTRA_HOTSPOT_NO_AUTH)) {
                boolean allow = intent.getBooleanExtra(EXTRA_HOTSPOT_NO_AUTH, true);
                TunnelStats.hotspotNoAuth.set(allow);
                getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE)
                        .edit().putBoolean(TunnelStats.KEY_HOTSPOT_NO_AUTH, allow).commit();
            }
            if (TunnelStats.running.get()) {
                return START_STICKY;
            }
        }

        userStopped = false;
        String suppliedToken = intent != null ? intent.getStringExtra(EXTRA_TOKEN) : null;
        if (suppliedToken != null && !suppliedToken.trim().isEmpty()) {
            boolean tokenChanged = !suppliedToken.trim().equals(TunnelStats.currentToken);
            saveToken(this, suppliedToken.trim());
            if (tokenChanged && TunnelStats.running.get()) {
                stopTunnelServers();
            }
        }

        String token = getOrCreateToken(this);
        SharedPreferences prefs = getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        TunnelStats.hotspotNoAuth.set(prefs.getBoolean(TunnelStats.KEY_HOTSPOT_NO_AUTH, true));
        setRunningDesired(true);

        Notification notif = buildNotification("Tünel aktif — USB & Hotspot hazır (10808/10809)");
        if (Build.VERSION.SDK_INT >= 34) {
            startForeground(NOTIF_ID, notif, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE);
        } else {
            startForeground(NOTIF_ID, notif);
        }

        if (!TunnelStats.running.get()) {
            startTunnelServers(token);
        }
        scheduleKeepAliveAlarm();

        return START_STICKY;
    }

    @Override
    public void onTaskRemoved(Intent rootIntent) {
        // Samsung One UI may attempt to stop services on Recents swipe; immediately schedule resurrection
        if (!userStopped && isRunningDesired()) {
            Log.i(TAG, "Task removed; ensuring TunnelService stays alive");
            scheduleImmediateRestart();
        }
        super.onTaskRemoved(rootIntent);
    }

    @Override
    public void onDestroy() {
        stopTunnelServers();
        if (!userStopped && isRunningDesired()) {
            Log.w(TAG, "TunnelService destroyed unexpectedly by system; scheduling immediate restart");
            scheduleImmediateRestart();
        }
        super.onDestroy();
    }

    private void scheduleKeepAliveAlarm() {
        try {
            AlarmManager am = (AlarmManager) getSystemService(ALARM_SERVICE);
            if (am == null) return;
            Intent i = new Intent(this, BootReceiver.class);
            i.setAction(ACTION_KEEPALIVE_BROADCAST);
            PendingIntent pi = PendingIntent.getBroadcast(
                    this, REQ_KEEPALIVE, i,
                    PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
            long triggerAt = SystemClock.elapsedRealtime() + KEEPALIVE_INTERVAL_MS;
            am.setInexactRepeating(AlarmManager.ELAPSED_REALTIME_WAKEUP, triggerAt, KEEPALIVE_INTERVAL_MS, pi);
        } catch (Exception e) {
            Log.w(TAG, "KeepAlive alarm warning: " + e.getMessage());
        }
    }

    private void scheduleImmediateRestart() {
        try {
            AlarmManager am = (AlarmManager) getSystemService(ALARM_SERVICE);
            if (am == null) return;
            Intent i = new Intent(this, BootReceiver.class);
            i.setAction(ACTION_RESTART_BROADCAST);
            PendingIntent pi = PendingIntent.getBroadcast(
                    this, REQ_RESTART, i,
                    PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
            long triggerAt = SystemClock.elapsedRealtime() + 2000L;
            am.setAndAllowWhileIdle(AlarmManager.ELAPSED_REALTIME_WAKEUP, triggerAt, pi);
        } catch (Exception e) {
            Log.w(TAG, "Restart alarm warning: " + e.getMessage());
        }
    }

    private void cancelWatchdogAlarms() {
        try {
            AlarmManager am = (AlarmManager) getSystemService(ALARM_SERVICE);
            if (am == null) return;
            Intent k = new Intent(this, BootReceiver.class);
            k.setAction(ACTION_KEEPALIVE_BROADCAST);
            am.cancel(PendingIntent.getBroadcast(this, REQ_KEEPALIVE, k,
                    PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE));

            Intent r = new Intent(this, BootReceiver.class);
            r.setAction(ACTION_RESTART_BROADCAST);
            am.cancel(PendingIntent.getBroadcast(this, REQ_RESTART, r,
                    PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE));
        } catch (Exception ignored) {
        }
    }

    private void startTunnelServers(String token) {
        try {
            acquireLocks();
            TunnelStats.resetSession();
            TunnelStats.currentToken = token;

            socks5Server = new Socks5Server(
                    TunnelStats.DEFAULT_SOCKS_PORT,
                    TunnelStats.DEFAULT_USERNAME,
                    token);
            socks5Server.start();

            httpProxyServer = new HttpProxyServer(
                    TunnelStats.DEFAULT_HTTP_PORT,
                    TunnelStats.DEFAULT_USERNAME,
                    token);
            httpProxyServer.start();

            TunnelStats.running.set(true);
            Log.i(TAG, "PhoneTunnel servers started successfully");
        } catch (Exception e) {
            Log.e(TAG, "Failed to start tunnel servers", e);
            TunnelStats.lastError = e.getMessage();
            stopTunnelServers();
        }
    }

    private void stopTunnelServers() {
        TunnelStats.running.set(false);
        if (socks5Server != null) {
            socks5Server.stop();
            socks5Server = null;
        }
        if (httpProxyServer != null) {
            httpProxyServer.stop();
            httpProxyServer = null;
        }
        releaseLocks();
    }

    private void acquireLocks() {
        try {
            PowerManager pm = (PowerManager) getSystemService(POWER_SERVICE);
            if (pm != null && (wakeLock == null || !wakeLock.isHeld())) {
                wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "PhoneTunnel::TunnelLock");
                wakeLock.acquire();
            }
            WifiManager wm = (WifiManager) getApplicationContext().getSystemService(WIFI_SERVICE);
            if (wm != null && (wifiLock == null || !wifiLock.isHeld())) {
                int mode = Build.VERSION.SDK_INT >= 29
                        ? WifiManager.WIFI_MODE_FULL_LOW_LATENCY
                        : WifiManager.WIFI_MODE_FULL_HIGH_PERF;
                wifiLock = wm.createWifiLock(mode, "PhoneTunnel::WifiLock");
                wifiLock.acquire();
            }
        } catch (Exception e) {
            Log.w(TAG, "Lock acquire warning: " + e.getMessage());
        }
    }

    private void releaseLocks() {
        try {
            if (wakeLock != null && wakeLock.isHeld()) wakeLock.release();
        } catch (Exception ignored) {
        }
        try {
            if (wifiLock != null && wifiLock.isHeld()) wifiLock.release();
        } catch (Exception ignored) {
        }
    }

    private boolean isRunningDesired() {
        SharedPreferences prefs = getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        return prefs.getBoolean(TunnelStats.KEY_RUNNING_DESIRED, true);
    }

    private void setRunningDesired(boolean desired) {
        SharedPreferences prefs = getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        prefs.edit().putBoolean(TunnelStats.KEY_RUNNING_DESIRED, desired).commit();
    }

    private void createNotificationChannel() {
        NotificationChannel channel = new NotificationChannel(
                CHANNEL_ID,
                "PhoneTunnel Arka Plan Servisi",
                NotificationManager.IMPORTANCE_LOW);
        channel.setDescription("Mac için sürekli USB ve Hotspot internet tüneli");
        NotificationManager nm = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        if (nm != null) {
            nm.createNotificationChannel(channel);
        }
    }

    private Notification buildNotification(String text) {
        Intent openIntent = new Intent(this, MainActivity.class);
        PendingIntent openPi = PendingIntent.getActivity(
                this, 0, openIntent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);

        Intent stopIntent = new Intent(this, TunnelService.class);
        stopIntent.setAction(ACTION_STOP);
        PendingIntent stopPi = PendingIntent.getService(
                this, 1, stopIntent,
                PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);

        return new Notification.Builder(this, CHANNEL_ID)
                .setContentTitle("PhoneTunnel Çalışıyor")
                .setContentText(text)
                .setSmallIcon(R.drawable.ic_tunnel)
                .setOngoing(true)
                .setContentIntent(openPi)
                .addAction(new Notification.Action.Builder(
                        null, "Durdur", stopPi).build())
                .build();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
