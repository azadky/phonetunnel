package com.phonetunnel.app;

import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicLong;

public final class TunnelStats {
    public static final int DEFAULT_SOCKS_PORT = 10808;
    public static final int DEFAULT_HTTP_PORT = 10809;
    public static final String PREFS_NAME = "phonetunnel_prefs";
    public static final String KEY_TOKEN = "auth_token";
    public static final String KEY_AUTO_START = "auto_start";
    public static final String KEY_RUNNING_DESIRED = "running_desired";
    public static final String KEY_HOTSPOT_NO_AUTH = "hotspot_no_auth";
    public static final String DEFAULT_USERNAME = "tunnel";

    public static final AtomicBoolean running = new AtomicBoolean(false);
    public static final AtomicBoolean hotspotNoAuth = new AtomicBoolean(true);
    public static final AtomicInteger activeTcp = new AtomicInteger(0);
    public static final AtomicInteger activeUdp = new AtomicInteger(0);
    public static final AtomicLong totalConnections = new AtomicLong(0);
    public static final AtomicLong bytesTx = new AtomicLong(0);
    public static final AtomicLong bytesRx = new AtomicLong(0);
    public static final AtomicLong startTimeMs = new AtomicLong(0);
    public static volatile String currentToken = "";
    public static volatile String lastError = "";

    public static void resetSession() {
        activeTcp.set(0);
        activeUdp.set(0);
        totalConnections.set(0);
        bytesTx.set(0);
        bytesRx.set(0);
        startTimeMs.set(System.currentTimeMillis());
        lastError = "";
    }

    public static List<String> getLocalIpv4Addresses() {
        List<String> out = new ArrayList<>();
        try {
            for (NetworkInterface nif : Collections.list(NetworkInterface.getNetworkInterfaces())) {
                if (!nif.isUp() || nif.isLoopback()) continue;
                String name = nif.getName();
                for (InetAddress addr : Collections.list(nif.getInetAddresses())) {
                    if (addr instanceof Inet4Address) {
                        out.add(name + ": " + addr.getHostAddress());
                    }
                }
            }
        } catch (Exception ignored) {
        }
        return out;
    }

    public static boolean isPrivateClient(InetAddress addr) {
        return addr != null && (addr.isLoopbackAddress() || addr.isSiteLocalAddress() || addr.isLinkLocalAddress());
    }

    public static String formatBytes(long bytes) {
        if (bytes < 1024) return bytes + " B";
        double kb = bytes / 1024.0;
        if (kb < 1024) return String.format("%.1f KB", kb);
        double mb = kb / 1024.0;
        if (mb < 1024) return String.format("%.2f MB", mb);
        return String.format("%.2f GB", mb / 1024.0);
    }
}
