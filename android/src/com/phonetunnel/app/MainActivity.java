package com.phonetunnel.app;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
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
    private volatile String currentHotspotIp = "192.168.43.1";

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
        LinearLayout outer = new LinearLayout(this);
        outer.setOrientation(LinearLayout.VERTICAL);
        outer.setBackgroundColor(Color.parseColor("#0E1117"));

        ScrollView scroll = new ScrollView(this);
        scroll.setFillViewport(true);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f));
        outer.addView(scroll);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setPadding(dp(16), dp(10), dp(16), dp(14));
        scroll.addView(root);

        // Inset outer container so content NEVER renders behind status bar or 3-button navigation bar
        outer.setOnApplyWindowInsetsListener((v, insets) -> {
            if (Build.VERSION.SDK_INT >= 30) {
                android.graphics.Insets bars = insets.getInsets(
                        WindowInsets.Type.systemBars() | WindowInsets.Type.displayCutout());
                v.setPadding(bars.left, bars.top, bars.right, bars.bottom);
            } else {
                @SuppressWarnings("deprecation")
                int top = insets.getSystemWindowInsetTop();
                @SuppressWarnings("deprecation")
                int bottom = insets.getSystemWindowInsetBottom();
                v.setPadding(0, top, 0, bottom);
            }
            return insets;
        });

        TextView title = new TextView(this);
        title.setText("PhoneTunnel");
        title.setTextColor(Color.WHITE);
        title.setTextSize(22);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        root.addView(title);

        TextView subtitle = new TextView(this);
        subtitle.setText("Mac için Sürekli USB & Hotspot İnternet Tüneli");
        subtitle.setTextColor(Color.parseColor("#8B949E"));
        subtitle.setTextSize(12.5f);
        subtitle.setPadding(0, dp(2), 0, dp(10));
        root.addView(subtitle);

        statusBadge = new TextView(this);
        statusBadge.setTextSize(14);
        statusBadge.setTypeface(Typeface.DEFAULT_BOLD);
        statusBadge.setPadding(dp(12), dp(8), dp(12), dp(8));
        statusBadge.setGravity(Gravity.CENTER);
        root.addView(statusBadge);

        toggleBtn = new Button(this);
        toggleBtn.setAllCaps(false);
        toggleBtn.setTextSize(15);
        toggleBtn.setTextColor(Color.parseColor("#0E1117"));
        LinearLayout.LayoutParams btnLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(44));
        btnLp.topMargin = dp(10);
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
        bootSwitch.setTextSize(13.5f);
        bootSwitch.setPadding(dp(4), dp(10), dp(4), dp(4));
        bootSwitch.setChecked(prefs.getBoolean(TunnelStats.KEY_AUTO_START, true));
        bootSwitch.setOnCheckedChangeListener((b, checked) ->
                prefs.edit().putBoolean(TunnelStats.KEY_AUTO_START, checked).apply());
        root.addView(bootSwitch);

        Switch hotspotNoAuthSwitch = new Switch(this);
        hotspotNoAuthSwitch.setText("Hotspot cihazlarına şifresiz proxy (Diğer telefonlar)");
        hotspotNoAuthSwitch.setTextColor(Color.WHITE);
        hotspotNoAuthSwitch.setTextSize(13.5f);
        hotspotNoAuthSwitch.setPadding(dp(4), dp(4), dp(4), dp(4));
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
        batteryBtn.setTextSize(13f);
        batteryBtn.setSingleLine(false);
        batteryBtn.setPadding(dp(12), dp(8), dp(12), dp(8));
        batteryBtn.setMinimumHeight(dp(40));
        batteryBtn.setBackground(roundRect("#1F2937", 10));
        LinearLayout.LayoutParams batLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        batLp.topMargin = dp(8);
        batteryBtn.setLayoutParams(batLp);
        batteryBtn.setOnClickListener(v -> openBatteryOptimizationSettings());
        root.addView(batteryBtn);

        Button helpBtn = new Button(this);
        helpBtn.setAllCaps(false);
        helpBtn.setText("? Nasıl Bağlanılır? (iPhone / Android / Mac)");
        helpBtn.setTextColor(Color.parseColor("#58A6FF"));
        helpBtn.setTextSize(13f);
        helpBtn.setPadding(dp(12), dp(8), dp(12), dp(8));
        helpBtn.setMinimumHeight(dp(40));
        helpBtn.setBackground(roundRect("#162032", 10));
        LinearLayout.LayoutParams helpLp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        helpLp.topMargin = dp(8);
        helpLp.bottomMargin = dp(4);
        helpBtn.setLayoutParams(helpLp);
        helpBtn.setOnClickListener(v -> showConnectHelpDialog());
        root.addView(helpBtn);

        setContentView(outer);
        outer.requestApplyInsets();
    }

    private void showConnectHelpDialog() {
        final String ip = currentHotspotIp;
        final String token = TunnelStats.currentToken;
        String guide = "Önce bu telefonda Mobil Erişim Noktası (Hotspot) açın ve yukarıdaki durumun AKTİF olduğundan emin olun.\n\n"
                + "1) iPhone (Uygulamasız — Wi-Fi Proxy)\n"
                + "• Ayarlar → Wi-Fi → Bu telefonun Hotspot ağına bağlanın.\n"
                + "• Ağın sağındaki mavi (i) simgesine dokunun.\n"
                + "• En alta inin → Proxy'yi Ayarla → Elle (Manual).\n"
                + "• Sunucu : " + ip + "\n"
                + "• Kapı   : " + TunnelStats.DEFAULT_HTTP_PORT + "\n"
                + "• Kimlik Doğrulama: Kapalı (şifresiz proxy açıksa).\n"
                + "• Sağ üstten Kaydet'e basın.\n\n"
                + "2) Başka Android Telefon (Wi-Fi Proxy)\n"
                + "• Ayarlar → Wi-Fi → Hotspot ağı ayarlarına (dişli) dokunun.\n"
                + "• Proxy → Manuel seçin.\n"
                + "• Sunucu : " + ip + "\n"
                + "• Port   : " + TunnelStats.DEFAULT_HTTP_PORT + "\n"
                + "• Kaydet'e basın.\n\n"
                + "3) Oyunlar / Tüm Uygulamalar (SOCKS5 VPN)\n"
                + "• iPhone'da Potatso / Streisand / Shadowrocket gibi bir SOCKS5 istemcisine:\n"
                + "  Sunucu: " + ip + "  |  Port: " + TunnelStats.DEFAULT_SOCKS_PORT + "\n"
                + "  Kullanıcı: " + TunnelStats.DEFAULT_USERNAME + "\n"
                + "  Şifre: " + token + "\n\n"
                + "4) Mac (PhoneTunnel.app)\n"
                + "• USB ile bağlayın veya Hotspot'a katılın — otomatik bağlanır.";

        new AlertDialog.Builder(this, android.R.style.Theme_DeviceDefault_Dialog_Alert)
                .setTitle("Diğer Cihazlardan Nasıl Bağlanılır?")
                .setMessage(guide)
                .setPositiveButton("Tamam", null)
                .setNeutralButton("Hotspot IP Kopyala", (d, w) -> {
                    ClipboardManager cm = (ClipboardManager) getSystemService(CLIPBOARD_SERVICE);
                    if (cm != null) {
                        cm.setPrimaryClip(ClipData.newPlainText("Hotspot IP", ip));
                        Toast.makeText(this, "IP kopyalandı: " + ip, Toast.LENGTH_SHORT).show();
                    }
                })
                .show();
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
        String stats = "TCP: " + TunnelStats.activeTcp.get()
                + "  |  UDP: " + TunnelStats.activeUdp.get()
                + "  |  Toplam: " + TunnelStats.totalConnections.get()
                + "\nGönderilen: " + TunnelStats.formatBytes(TunnelStats.bytesTx.get())
                + "  |  İndirilen: " + TunnelStats.formatBytes(TunnelStats.bytesRx.get())
                + "\nÇalışma   : " + uptimeSec + " sn";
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
        currentHotspotIp = hotspotIp;
        tokenView.setText("iPhone / Android Wi-Fi Proxy: " + hotspotIp + ":" + TunnelStats.DEFAULT_HTTP_PORT
                + "\nSOCKS5: " + TunnelStats.DEFAULT_SOCKS_PORT + "  |  Kullanıcı: " + TunnelStats.DEFAULT_USERNAME
                + "\nToken : " + TunnelStats.currentToken);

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
        box.setBackground(roundRect("#161B22", 10));
        box.setPadding(dp(12), dp(9), dp(12), dp(9));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.topMargin = dp(10);
        box.setLayoutParams(lp);

        TextView h = new TextView(this);
        h.setText(header);
        h.setTextColor(Color.parseColor("#58A6FF"));
        h.setTextSize(12.5f);
        h.setTypeface(Typeface.DEFAULT_BOLD);
        box.addView(h);

        TextView body = new TextView(this);
        body.setTextColor(Color.parseColor("#E6EDF3"));
        body.setTextSize(12);
        body.setTypeface(Typeface.MONOSPACE);
        body.setPadding(0, dp(4), 0, 0);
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
