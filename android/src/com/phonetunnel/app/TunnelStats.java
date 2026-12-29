package com.phonetunnel.app;

import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.InterfaceAddress;
import java.net.NetworkInterface;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.Locale;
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
    public static final AtomicLong lastActivityMs = new AtomicLong(0);
    public static volatile String currentToken = "";
    public static volatile String lastError = "";

    public static void resetSession() {
        activeTcp.set(0);
        activeUdp.set(0);
        totalConnections.set(0);
        bytesTx.set(0);
        bytesRx.set(0);
        long now = System.currentTimeMillis();
        startTimeMs.set(now);
        lastActivityMs.set(now);
        lastError = "";
    }

    public static void touchActivity() {
        lastActivityMs.set(System.currentTimeMillis());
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

    /**
     * Returns true ONLY if clientAddr is loopback OR belongs to the subnet of an active
     * Hotspot / USB-tether interface (swlan*, ap*, rndis*, usb*), NOT public/hotel Wi-Fi (wlan0).
     */
    public static boolean isHotspotOrLoopbackClient(InetAddress clientAddr) {
        if (clientAddr == null) return false;
        if (clientAddr.isLoopbackAddress()) return true;
        if (!(clientAddr instanceof Inet4Address)) return false;

        int clientInt = ipv4ToInt(clientAddr.getAddress());
        try {
            for (NetworkInterface nif : Collections.list(NetworkInterface.getNetworkInterfaces())) {
                if (!nif.isUp() || nif.isLoopback()) continue;
                String n = nif.getName().toLowerCase(Locale.US);
                boolean isTetherIface = n.startsWith("swlan")
                        || n.startsWith("ap")
                        || n.startsWith("softap")
                        || n.startsWith("wlan1")
                        || n.startsWith("wlan2")
                        || n.startsWith("rndis")
                        || n.startsWith("usb")
                        || n.startsWith("bt-pan");
                if (!isTetherIface) continue;

                for (InterfaceAddress ia : nif.getInterfaceAddresses()) {
                    InetAddress a = ia.getAddress();
                    if (!(a instanceof Inet4Address)) continue;
                    int prefix = ia.getNetworkPrefixLength();
                    if (prefix <= 0 || prefix > 32) continue;
                    int mask = prefix == 32 ? 0xFFFFFFFF : (~0 << (32 - prefix));
                    int ifaceInt = ipv4ToInt(a.getAddress());
                    if ((clientInt & mask) == (ifaceInt & mask)) {
                        return true;
                    }
                }
            }
        } catch (Exception ignored) {
        }
        return false;
    }

    /** Blocks SSRF targets on the phone itself (loopback / unspecified / link-local). */
    public static boolean isBlockedTarget(InetAddress target) {
        if (target == null) return true;
        return target.isLoopbackAddress() || target.isAnyLocalAddress() || target.isLinkLocalAddress();
    }

    /** Prefer IPv4 address when resolving hostnames on IPv4-only mobile carriers. */
    public static InetAddress resolvePreferIPv4(String host) throws java.net.UnknownHostException {
        InetAddress[] all = InetAddress.getAllByName(host);
        for (InetAddress a : all) {
            if (a instanceof Inet4Address) return a;
        }
        return all[0];
    }

    private static int ipv4ToInt(byte[] b) {
        return ((b[0] & 0xFF) << 24)
                | ((b[1] & 0xFF) << 16)
                | ((b[2] & 0xFF) << 8)
                | (b[3] & 0xFF);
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
