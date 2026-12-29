package com.phonetunnel.app;

import android.Manifest;
import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.os.PowerManager;
import android.provider.Settings;
import android.view.Gravity;
import android.view.WindowInsets;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import java.util.Collections;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;

public final class MainActivity extends Activity {
    private TextView statusBadge;
    private TextView statsView;
    private TextView ipView;
    private TextView tokenView;
    private Button toggleBtn;
    private Button batteryBtn;

    private final ExecutorService bg = Executors.newSingleThreadExecutor();
    private final AtomicBoolean refreshingIps = new AtomicBoolean(false);
    private volatile List<String> cachedIps = Collections.emptyList();

    private final Handler handler = new Handler(Looper.getMainLooper());
    private final Runnable refreshTask = new Runnable() {
        @Override
        public void run() {
            refreshInterfacesAsync();
            updateUi();
            handler.postDelayed(this, 1000);
        }
    };

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        if (Build.VERSION.SDK_INT >= 33) {
            if (checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
                requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 100);
            }
        }

        TunnelService.getOrCreateToken(this);
        buildLayout();
        refreshInterfacesAsync();
        updateUi();
    }

    private void buildLayout() {
        ScrollView scroll = new ScrollView(this);
        scroll.setBackgroundColor(Color.parseColor("#0E1117"));
        scroll.setFillViewport(true);
        scroll.setClipToPadding(false);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        final int padH = dp(18);
        final int padTop = dp(24);
        final int padBottom = dp(32);
        root.setPadding(padH, padTop, padH, padBottom);
        scroll.addView(root);

        // Properly inset for Android 15/16/17 edge-to-edge status & bottom navigation bars
        scroll.setOnApplyWindowInsetsListener((v, insets) -> {
            if (Build.VERSION.SDK_INT >= 30) {
                android.graphics.Insets bars = insets.getInsets(
                        WindowInsets.Type.systemBars() | WindowInsets.Type.displayCutout());
                root.setPadding(
                        padH + bars.left,
                        dp(16) + bars.top,
                        padH + bars.right,
                        dp(28) + bars.bottom);
            } else {
                @SuppressWarnings("deprecation")
                int top = insets.getSystemWindowInsetTop();
                @SuppressWarnings("deprecation")
                int bottom = insets.getSystemWindowInsetBottom();
                root.setPadding(padH, dp(16) + top, padH, dp(28) + bottom);
            }
            return insets;
        });

        TextView title = new TextView(this);
        title.setText("PhoneTunnel");
        title.setTextColor(Color.WHITE);
        title.setTextSize(26);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        root.addView(title);

        TextView subtitle = new TextView(this);
        subtitle.setText("Mac için Sürekli USB & Hotspot İnternet Tüneli");
        subtitle.setTextColor(Color.parseColor("#8B949E"));
        subtitle.setTextSize(14);
        subtitle.setPadding(0, dp(4), 0, dp(16));
        root.addView(subtitle);

        statusBadge = new TextView(this);
        statusBadge.setTextSize(15);
        statusBadge.setTypeface(Typeface.DEFAULT_BOLD);
        statusBadge.setPadding(dp(14), dp(10), dp(14), dp(10));
        statusBadge.setGravity(Gravity.CENTER);
        root.addView(statusBadge);

        toggleBtn = new Button(this);
        toggleBtn.setAllCaps(false);
        toggleBtn.setTextSize(16);
        toggleBtn.setTextColor(Color.parseColor("#0E1117"));
        LinearLayout.LayoutParams btnLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(52));
        btnLp.topMargin = dp(14);
        toggleBtn.setLayoutParams(btnLp);
        toggleBtn.setOnClickListener(v -> {
            Intent svc = new Intent(this, TunnelService.class);
            if (TunnelStats.running.get()) {
                svc.setAction(TunnelService.ACTION_STOP);
                startService(svc);
            } else {
                svc.setAction(TunnelService.ACTION_START);
                startForegroundService(svc);
            }
            handler.postDelayed(this::updateUi, 300);
        });
        root.addView(toggleBtn);

        statsView = makeCard(root, "Durum & Trafik");
        ipView = makeCard(root, "Ağ Arayüzleri (Hotspot / Mobil)");
        tokenView = makeCard(root, "Bağlantı Bilgileri (Kopyalamak için dokun)");
        tokenView.setOnClickListener(v -> {
            ClipboardManager cm = (ClipboardManager) getSystemService(CLIPBOARD_SERVICE);
            if (cm != null) {
                cm.setPrimaryClip(ClipData.newPlainText("PhoneTunnel Token", TunnelStats.currentToken));
                Toast.makeText(this, "Token kopyalandı", Toast.LENGTH_SHORT).show();
            }
        });

        SharedPreferences prefs = getSharedPreferences(TunnelStats.PREFS_NAME, MODE_PRIVATE);
        Switch bootSwitch = new Switch(this);
        bootSwitch.setText("Telefon açıldığında otomatik başlat");
        bootSwitch.setTextColor(Color.WHITE);
        bootSwitch.setTextSize(14);
        bootSwitch.setPadding(dp(4), dp(16), dp(4), dp(8));
        bootSwitch.setChecked(prefs.getBoolean(TunnelStats.KEY_AUTO_START, true));
        bootSwitch.setOnCheckedChangeListener((b, checked) ->
                prefs.edit().putBoolean(TunnelStats.KEY_AUTO_START, checked).apply());
        root.addView(bootSwitch);

        Switch hotspotNoAuthSwitch = new Switch(this);
        hotspotNoAuthSwitch.setText("Hotspot cihazlarına şifresiz proxy (Diğer telefonlar)");
        hotspotNoAuthSwitch.setTextColor(Color.WHITE);
        hotspotNoAuthSwitch.setTextSize(14);
        hotspotNoAuthSwitch.setPadding(dp(4), dp(8), dp(4), dp(8));
        boolean noAuthEnabled = prefs.getBoolean(TunnelStats.KEY_HOTSPOT_NO_AUTH, true);
        TunnelStats.hotspotNoAuth.set(noAuthEnabled);
        hotspotNoAuthSwitch.setChecked(noAuthEnabled);
        hotspotNoAuthSwitch.setOnCheckedChangeListener((b, checked) -> {
            TunnelStats.hotspotNoAuth.set(checked);
            prefs.edit().putBoolean(TunnelStats.KEY_HOTSPOT_NO_AUTH, checked).apply();
        });
        root.addView(hotspotNoAuthSwitch);

        batteryBtn = new Button(this);
        batteryBtn.setAllCaps(false);
        batteryBtn.setText("Pil Kısıtlamasını Kaldır (Sürekli Çalışma)");
        batteryBtn.setTextColor(Color.WHITE);
        batteryBtn.setTextSize(14);
        batteryBtn.setSingleLine(false);
        batteryBtn.setPadding(dp(14), dp(12), dp(14), dp(12));
        batteryBtn.setMinimumHeight(dp(48));
        batteryBtn.setBackground(roundRect("#1F2937", 10));
        LinearLayout.LayoutParams batLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        batLp.topMargin = dp(14);
        batLp.bottomMargin = dp(8);
        batteryBtn.setLayoutParams(batLp);
        batteryBtn.setOnClickListener(v -> openBatteryOptimizationSettings());
        root.addView(batteryBtn);

        setContentView(scroll);
        scroll.requestApplyInsets();
    }

    private void openBatteryOptimizationSettings() {
        try {
            Intent i = new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS);
            i.setData(Uri.parse("package:" + getPackageName()));
            startActivity(i);
        } catch (Exception e) {
            try {
                startActivity(new Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS));
            } catch (Exception ignored) {
                Toast.makeText(this, "Ayarlar > Uygulamalar > PhoneTunnel > Pil > Kısıtlanmamış seçin", Toast.LENGTH_LONG).show();
            }
        }
    }

    private void refreshInterfacesAsync() {
        if (!refreshingIps.compareAndSet(false, true)) return;
        bg.execute(() -> {
            try {
                cachedIps = TunnelStats.getLocalIpv4Addresses();
            } finally {
                refreshingIps.set(false);
            }
        });
    }

    private void updateUi() {
        boolean isRunning = TunnelStats.running.get();
        if (isRunning) {
            statusBadge.setText("● AKTİF — TÜNEL ÇALIŞIYOR");
            statusBadge.setTextColor(Color.parseColor("#00D4AA"));
            statusBadge.setBackground(roundRect("#0F2D27", 10));
            toggleBtn.setText("Tüneli Durdur");
            toggleBtn.setBackground(roundRect("#F85149", 10));
            toggleBtn.setTextColor(Color.WHITE);
        } else {
            statusBadge.setText("○ DURDURULDU");
            statusBadge.setTextColor(Color.parseColor("#F0883E"));
            statusBadge.setBackground(roundRect("#2B1F14", 10));
            toggleBtn.setText("Tüneli Başlat");
            toggleBtn.setBackground(roundRect("#00D4AA", 10));
            toggleBtn.setTextColor(Color.parseColor("#0E1117"));
        }

        long uptimeSec = isRunning && TunnelStats.startTimeMs.get() > 0
                ? (System.currentTimeMillis() - TunnelStats.startTimeMs.get()) / 1000L
                : 0;
        String stats = "Aktif TCP  : " + TunnelStats.activeTcp.get()
                + "\nAktif UDP  : " + TunnelStats.activeUdp.get()
                + "\nToplam Bağ.: " + TunnelStats.totalConnections.get()
                + "\nGönderilen : " + TunnelStats.formatBytes(TunnelStats.bytesTx.get())
                + "\nİndirilen  : " + TunnelStats.formatBytes(TunnelStats.bytesRx.get())
                + "\nÇalışma    : " + uptimeSec + " sn";
        if (TunnelStats.lastError != null && !TunnelStats.lastError.isEmpty()) {
            stats += "\nSon Hata   : " + TunnelStats.lastError;
        }
        statsView.setText(stats);

        List<String> ips = cachedIps;
        if (ips.isEmpty()) {
            ipView.setText("Aktif IPv4 arayüzü bulunamadı");
        } else {
            StringBuilder sb = new StringBuilder();
            for (int i = 0; i < ips.size(); i++) {
                if (i > 0) sb.append("\n");
                sb.append(ips.get(i));
            }
            ipView.setText(sb.toString());
        }

        String hotspotIp = "192.168.43.1";
        for (String entry : ips) {
            if (entry.startsWith("swlan") || entry.startsWith("ap") || entry.startsWith("softap") || entry.startsWith("wlan1")) {
                int idx = entry.indexOf(':');
                if (idx > 0) hotspotIp = entry.substring(idx + 1).trim();
            }
        }
        tokenView.setText("Diğer Telefon / iPhone Wi-Fi Proxy:\n  Sunucu   : " + hotspotIp
                + "\n  Port     : " + TunnelStats.DEFAULT_HTTP_PORT
                + "\n\nSOCKS5 Port: " + TunnelStats.DEFAULT_SOCKS_PORT
                + "\nKullanıcı  : " + TunnelStats.DEFAULT_USERNAME
                + "\nToken      : " + TunnelStats.currentToken);

        PowerManager pm = (PowerManager) getSystemService(POWER_SERVICE);
        if (pm != null && pm.isIgnoringBatteryOptimizations(getPackageName())) {
            batteryBtn.setText("✓ Pil Kısıtlaması Kaldırıldı (Hazır)");
            batteryBtn.setEnabled(false);
        } else {
            batteryBtn.setText("Pil Kısıtlamasını Kaldır (Sürekli Çalışma)");
            batteryBtn.setEnabled(true);
        }
    }

    private TextView makeCard(LinearLayout parent, String header) {
        LinearLayout box = new LinearLayout(this);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setBackground(roundRect("#161B22", 12));
        box.setPadding(dp(14), dp(12), dp(14), dp(12));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.topMargin = dp(14);
        box.setLayoutParams(lp);

        TextView h = new TextView(this);
        h.setText(header);
        h.setTextColor(Color.parseColor("#58A6FF"));
        h.setTextSize(13);
        h.setTypeface(Typeface.DEFAULT_BOLD);
        box.addView(h);

        TextView body = new TextView(this);
        body.setTextColor(Color.parseColor("#E6EDF3"));
        body.setTextSize(13);
        body.setTypeface(Typeface.MONOSPACE);
        body.setPadding(0, dp(6), 0, 0);
        box.addView(body);

        parent.addView(box);
        return body;
    }

    private GradientDrawable roundRect(String hex, int radiusDp) {
        GradientDrawable d = new GradientDrawable();
        d.setColor(Color.parseColor(hex));
        d.setCornerRadius(dp(radiusDp));
        return d;
    }

    private int dp(int v) {
        return Math.round(v * getResources().getDisplayMetrics().density);
    }

    @Override
    protected void onResume() {
        super.onResume();
        handler.post(refreshTask);
    }

    @Override
    protected void onPause() {
        removeCallbacksSafe();
        super.onPause();
    }

    private void removeCallbacksSafe() {
        handler.removeCallbacks(refreshTask);
    }

    @Override
    protected void onDestroy() {
        handler.removeCallbacks(refreshTask);
        bg.shutdownNow();
        super.onDestroy();
    }
}
