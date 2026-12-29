package com.phonetunnel.app;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ServiceInfo;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;
import android.util.Log;

import java.security.SecureRandom;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;

public final class TunnelService extends Service {
    private static final String TAG = "PhoneTunnel.Service";
    private static final String CHANNEL_ID = "phonetunnel_channel";
    private static final int NOTIF_ID = 10808;
    private static final long LOCK_IDLE_RELEASE_MS = 30_000L;
    private static final long WAKELOCK_LEASE_MS = 10 * 60 * 1000L;
    private static final long WAKELOCK_REFRESH_MARGIN_MS = 2 * 60 * 1000L;

    public static final String ACTION_START = "com.phonetunnel.app.START";
    public static final String ACTION_STOP = "com.phonetunnel.app.STOP";
    public static final String ACTION_UPDATE_CONFIG = "com.phonetunnel.app.UPDATE_CONFIG";
    public static final String EXTRA_TOKEN = "token";
    public static final String EXTRA_HOTSPOT_NO_AUTH = "hotspot_no_auth";

    private Socks5Server socks5Server;
    private HttpProxyServer httpProxyServer;
    private PowerManager.WakeLock wakeLock;
    private long wakeLockExpiresAtMs = 0L;
    private ScheduledExecutorService lockScheduler;
    private final Object lockGuard = new Object();

    public static String getOrCreateToken(Context ctx) {
        SharedPreferences prefs = ctx.getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        String token = prefs.getString(TunnelStats.KEY_TOKEN, null);
        if (token == null || token.trim().isEmpty()) {
            token = generateRandomToken();
            prefs.edit().putString(TunnelStats.KEY_TOKEN, token).apply();
        }
        TunnelStats.currentToken = token;
        return token;
    }

    public static void saveToken(Context ctx, String token) {
        if (token == null || token.trim().isEmpty()) return;
        SharedPreferences prefs = ctx.getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        prefs.edit().putString(TunnelStats.KEY_TOKEN, token.trim()).apply();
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
            setRunningDesired(false);
            stopTunnelServers();
            stopForeground(STOP_FOREGROUND_REMOVE);
            stopSelf();
            return START_NOT_STICKY;
        }

        if (ACTION_UPDATE_CONFIG.equals(action)) {
            if (intent != null && intent.hasExtra(EXTRA_HOTSPOT_NO_AUTH)) {
                boolean allow = intent.getBooleanExtra(EXTRA_HOTSPOT_NO_AUTH, true);
                TunnelStats.hotspotNoAuth.set(allow);
                getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE)
                        .edit().putBoolean(TunnelStats.KEY_HOTSPOT_NO_AUTH, allow).apply();
            }
            if (!TunnelStats.running.get()) {
                stopSelf();
                return START_NOT_STICKY;
            }
            return START_STICKY;
        }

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
            boolean ok = startTunnelServers(token);
            if (!ok) {
                // Never leave a zombie foreground service with closed ports
                stopForeground(STOP_FOREGROUND_REMOVE);
                stopSelf();
                return START_NOT_STICKY;
            }
        }

        return START_STICKY;
    }

    private boolean startTunnelServers(String token) {
        try {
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
            startDynamicLockMonitor();
            Log.i(TAG, "PhoneTunnel servers started successfully");
            return true;
        } catch (Exception e) {
            Log.e(TAG, "Failed to start tunnel servers", e);
            TunnelStats.lastError = e.getMessage();
            stopTunnelServers();
            return false;
        }
    }

    private void stopTunnelServers() {
        TunnelStats.running.set(false);
        stopDynamicLockMonitor();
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

    /**
     * Holds a finite PARTIAL_WAKE_LOCK ONLY while actual bytes are flowing (recentlyActive < 30s),
     * NOT on idle keep-alive sockets, and refreshes only when <2 min remain on the 10-min lease.
     * Avoids STA WifiLock drain and prevents Samsung SDHMS from revoking Doze exemption!
     */
    private void startDynamicLockMonitor() {
        stopDynamicLockMonitor();
        lockScheduler = Executors.newSingleThreadScheduledExecutor();
        lockScheduler.scheduleAtFixedRate(() -> {
            if (!TunnelStats.running.get()) return;
            long now = System.currentTimeMillis();
            boolean recentlyActive = (now - TunnelStats.lastActivityMs.get()) < LOCK_IDLE_RELEASE_MS;
            if (recentlyActive) {
                acquireWakeLockIfNeeded(now);
            } else {
                releaseLocks();
            }
        }, 5, 20, TimeUnit.SECONDS);
    }

    private void stopDynamicLockMonitor() {
        if (lockScheduler != null) {
            lockScheduler.shutdownNow();
            lockScheduler = null;
        }
    }

    private void acquireWakeLockIfNeeded(long now) {
        synchronized (lockGuard) {
            try {
                PowerManager pm = (PowerManager) getSystemService(POWER_SERVICE);
                if (pm == null) return;
                if (wakeLock == null) {
                    wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "PhoneTunnel::TunnelLock");
                    wakeLock.setReferenceCounted(false);
                }
                if (!wakeLock.isHeld() || (wakeLockExpiresAtMs - now) < WAKELOCK_REFRESH_MARGIN_MS) {
                    wakeLock.acquire(WAKELOCK_LEASE_MS);
                    wakeLockExpiresAtMs = now + WAKELOCK_LEASE_MS;
                }
            } catch (Exception e) {
                Log.w(TAG, "Lock acquire warning: " + e.getMessage());
            }
        }
    }

    private void releaseLocks() {
        synchronized (lockGuard) {
            try {
                if (wakeLock != null && wakeLock.isHeld()) wakeLock.release();
            } catch (Exception ignored) {
            }
            wakeLockExpiresAtMs = 0L;
        }
    }

    private void setRunningDesired(boolean desired) {
        SharedPreferences prefs = getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        prefs.edit().putBoolean(TunnelStats.KEY_RUNNING_DESIRED, desired).apply();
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
    public void onDestroy() {
        stopTunnelServers();
        super.onDestroy();
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }
}
