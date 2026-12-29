package com.phonetunnel.app;

import android.util.Base64;
import android.util.Log;

import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Future;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

public final class HttpProxyServer {
    private static final String TAG = "PhoneTunnel.HTTP";

    private final int port;
    private final String expectedUser;
    private final String expectedPass;
    private final ThreadPoolExecutor clientPool;
    private final ThreadPoolExecutor relayPool;
    private final Set<Socket> activeSockets = ConcurrentHashMap.newKeySet();
    private volatile boolean running = false;
    private ServerSocket serverSocket;
    private Thread acceptThread;

    public HttpProxyServer(int port, String expectedUser, String expectedPass) {
        this.port = port;
        this.expectedUser = expectedUser;
        this.expectedPass = expectedPass;
        this.clientPool = new ThreadPoolExecutor(
                4, 128, 15L, TimeUnit.SECONDS,
                new SynchronousQueue<>(),
                new ThreadPoolExecutor.AbortPolicy());
        this.clientPool.allowCoreThreadTimeOut(true);
        this.relayPool = new ThreadPoolExecutor(
                4, 128, 15L, TimeUnit.SECONDS,
                new SynchronousQueue<>(),
                new ThreadPoolExecutor.AbortPolicy());
        this.relayPool.allowCoreThreadTimeOut(true);
    }

    public void start() throws IOException {
        IOException lastEx = null;
        for (int attempt = 0; attempt < 3; attempt++) {
            try {
                ServerSocket ss = new ServerSocket();
                ss.setReuseAddress(true);
                ss.bind(new InetSocketAddress("0.0.0.0", port), 128);
                serverSocket = ss;
                lastEx = null;
                break;
            } catch (IOException e) {
                lastEx = e;
                try {
                    Thread.sleep(250);
                } catch (InterruptedException ie) {
                    Thread.currentThread().interrupt();
                    break;
                }
            }
        }
        if (lastEx != null) {
            throw lastEx;
        }

        running = true;
        acceptThread = new Thread(() -> {
            while (running) {
                try {
                    Socket client = serverSocket.accept();
                    client.setTcpNoDelay(true);
                    client.setKeepAlive(true);
                    activeSockets.add(client);
                    try {
                        clientPool.execute(() -> handleClient(client));
                    } catch (RejectedExecutionException rex) {
                        activeSockets.remove(client);
                        closeQuietly(client);
                    }
                } catch (IOException e) {
                    if (running) {
                        Log.w(TAG, "accept error: " + e.getMessage());
                        try {
                            Thread.sleep(50);
                        } catch (InterruptedException ie) {
                            break;
                        }
                    }
                }
            }
        }, "pt-http-accept");
        acceptThread.setDaemon(true);
        acceptThread.start();
        Log.i(TAG, "HTTP proxy listening on 0.0.0.0:" + port);
    }

    public void stop() {
        running = false;
        if (serverSocket != null) {
            try {
                serverSocket.close();
            } catch (IOException ignored) {
            }
            serverSocket = null;
        }
        for (Socket s : activeSockets) {
            closeQuietly(s);
        }
        activeSockets.clear();
        clientPool.shutdownNow();
        relayPool.shutdownNow();
    }

    private void handleClient(Socket client) {
        try {
            client.setSoTimeout(15000);
            BufferedInputStream in = new BufferedInputStream(client.getInputStream(), 32768);
            OutputStream out = client.getOutputStream();

            String requestLine = readLine(in);
            if (requestLine == null || requestLine.isEmpty()) return;

            String[] parts = requestLine.split(" ");
            if (parts.length < 3) return;
            String method = parts[0].trim();
            String target = parts[1].trim();
            String version = parts[2].trim();

            List<String> headers = new ArrayList<>();
            String proxyAuth = null;
            String headerToken = null;
            String line;
            while ((line = readLine(in)) != null && !line.isEmpty()) {
                headers.add(line);
                int colon = line.indexOf(':');
                if (colon > 0) {
                    String k = line.substring(0, colon).trim().toLowerCase(Locale.US);
                    String v = line.substring(colon + 1).trim();
                    if (k.equals("proxy-authorization")) {
                        proxyAuth = v;
                    } else if (k.equals("x-tunnel-token")) {
                        headerToken = v;
                    }
                }
            }

            boolean isHealthReq = method.equalsIgnoreCase("GET") && target.equals("/health");
            boolean allowLocalNoAuth = !isHealthReq
                    && TunnelStats.hotspotNoAuth.get()
                    && TunnelStats.isHotspotOrLoopbackClient(client.getInetAddress());
            boolean authorized = checkAuth(proxyAuth, headerToken) || allowLocalNoAuth;
            if (!authorized) {
                String resp = "HTTP/1.1 407 Proxy Authentication Required\r\n"
                        + "Proxy-Authenticate: Basic realm=\"PhoneTunnel\"\r\n"
                        + "Content-Length: 0\r\n"
                        + "Connection: close\r\n\r\n";
                out.write(resp.getBytes(StandardCharsets.US_ASCII));
                out.flush();
                return;
            }

            if (isHealthReq) {
                sendHealth(out);
                return;
            }

            TunnelStats.touchActivity();
            if (method.equalsIgnoreCase("CONNECT")) {
                handleConnect(client, in, out, target);
            } else {
                handlePlainHttp(client, in, out, method, target, version, headers);
            }
        } catch (IOException ignored) {
        } finally {
            activeSockets.remove(client);
            closeQuietly(client);
        }
    }

    private void sendHealth(OutputStream out) throws IOException {
        long uptime = TunnelStats.startTimeMs.get() > 0
                ? (System.currentTimeMillis() - TunnelStats.startTimeMs.get()) / 1000L
                : 0L;
        StringBuilder ipsJson = new StringBuilder("[");
        List<String> ips = TunnelStats.getLocalIpv4Addresses();
        for (int i = 0; i < ips.size(); i++) {
            if (i > 0) ipsJson.append(",");
            ipsJson.append("\"").append(ips.get(i).replace("\"", "")).append("\"");
        }
        ipsJson.append("]");

        String body = "{\"status\":\"ok\""
                + ",\"active_tcp\":" + TunnelStats.activeTcp.get()
                + ",\"active_udp\":" + TunnelStats.activeUdp.get()
                + ",\"total_conns\":" + TunnelStats.totalConnections.get()
                + ",\"bytes_tx\":" + TunnelStats.bytesTx.get()
                + ",\"bytes_rx\":" + TunnelStats.bytesRx.get()
                + ",\"uptime_sec\":" + uptime
                + ",\"ips\":" + ipsJson
                + "}";
        byte[] bodyBytes = body.getBytes(StandardCharsets.UTF_8);
        String resp = "HTTP/1.1 200 OK\r\n"
                + "Content-Type: application/json\r\n"
                + "Content-Length: " + bodyBytes.length + "\r\n"
                + "Connection: close\r\n\r\n";
        out.write(resp.getBytes(StandardCharsets.US_ASCII));
        out.write(bodyBytes);
        out.flush();
    }

    private static final class HostPort {
        final String host;
        final int port;
        HostPort(String h, int p) { this.host = h; this.port = p; }
    }

    private static HostPort parseHostPort(String authority, int defaultPort) {
        if (authority == null || authority.isEmpty()) return null;
        try {
            if (authority.startsWith("[")) {
                int end = authority.indexOf(']');
                if (end < 0) return null;
                String host = authority.substring(1, end);
                int port = defaultPort;
                if (end + 1 < authority.length()) {
                    if (authority.charAt(end + 1) != ':') return null;
                    port = Integer.parseInt(authority.substring(end + 2));
                }
                if (port <= 0 || port > 65535) return null;
                return new HostPort(host, port);
            }
            int colon = authority.lastIndexOf(':');
            if (colon > 0 && authority.indexOf(':') == colon) {
                String host = authority.substring(0, colon);
                int port = Integer.parseInt(authority.substring(colon + 1));
                if (port <= 0 || port > 65535) return null;
                return new HostPort(host, port);
            }
            return new HostPort(authority, defaultPort);
        } catch (NumberFormatException e) {
            return null;
        }
    }

    private void handleConnect(Socket client, InputStream clientIn, OutputStream clientOut, String target) {
        HostPort hp = parseHostPort(target, 443);
        if (hp == null) {
            writeStatus(clientOut, "400 Bad Request");
            return;
        }

        Socket remote = new Socket();
        activeSockets.add(remote);
        TunnelStats.activeTcp.incrementAndGet();
        TunnelStats.totalConnections.incrementAndGet();
        try {
            InetAddress resolved = TunnelStats.resolvePreferIPv4(hp.host);
            if (TunnelStats.isBlockedTarget(resolved)) {
                writeStatus(clientOut, "403 Forbidden");
                return;
            }
            remote.setTcpNoDelay(true);
            remote.setKeepAlive(true);
            remote.connect(new InetSocketAddress(resolved, hp.port), 12000);

            clientOut.write("HTTP/1.1 200 Connection Established\r\n\r\n".getBytes(StandardCharsets.US_ASCII));
            clientOut.flush();

            relayBidirectional(client, clientIn, clientOut, remote, false);
        } catch (RejectedExecutionException rex) {
            writeStatus(clientOut, "503 Service Unavailable");
        } catch (IOException e) {
            writeStatus(clientOut, "502 Bad Gateway");
        } finally {
            TunnelStats.activeTcp.decrementAndGet();
            activeSockets.remove(remote);
            closeQuietly(remote);
        }
    }

    private void handlePlainHttp(Socket client, InputStream clientIn, OutputStream clientOut,
                                 String method, String target, String version, List<String> headers) {
        Socket remote = new Socket();
        activeSockets.add(remote);
        TunnelStats.activeTcp.incrementAndGet();
        TunnelStats.totalConnections.incrementAndGet();
        try {
            URI uri = URI.create(target);
            String host = uri.getHost();
            int targetPort = uri.getPort() > 0 ? uri.getPort() : 80;
            String path = uri.getRawPath();
            if (path == null || path.isEmpty()) path = "/";
            if (uri.getRawQuery() != null) path += "?" + uri.getRawQuery();
            if (host == null) {
                for (String h : headers) {
                    if (h.toLowerCase(Locale.US).startsWith("host:")) {
                        HostPort hp = parseHostPort(h.substring(5).trim(), 80);
                        if (hp != null) {
                            host = hp.host;
                            targetPort = hp.port;
                        }
                        break;
                    }
                }
            }
            if (host == null) {
                writeStatus(clientOut, "400 Bad Request");
                return;
            }

            InetAddress resolved = TunnelStats.resolvePreferIPv4(host);
            if (TunnelStats.isBlockedTarget(resolved)) {
                writeStatus(clientOut, "403 Forbidden");
                return;
            }
            remote.setTcpNoDelay(true);
            remote.setKeepAlive(true);
            remote.connect(new InetSocketAddress(resolved, targetPort), 12000);

            OutputStream remoteOut = remote.getOutputStream();
            StringBuilder req = new StringBuilder();
            req.append(method).append(" ").append(path).append(" ").append(version).append("\r\n");
            for (String h : headers) {
                String lower = h.toLowerCase(Locale.US);
                if (lower.startsWith("proxy-authorization:")
                        || lower.startsWith("proxy-connection:")
                        || lower.startsWith("x-tunnel-token:")
                        || lower.startsWith("connection:")) {
                    continue;
                }
                req.append(h).append("\r\n");
            }
            req.append("Connection: close\r\n\r\n");
            byte[] reqBytes = req.toString().getBytes(StandardCharsets.ISO_8859_1);
            remoteOut.write(reqBytes);
            remoteOut.flush();
            TunnelStats.bytesTx.addAndGet(reqBytes.length);

            relayBidirectional(client, clientIn, clientOut, remote, true);
        } catch (Exception e) {
            writeStatus(clientOut, "502 Bad Gateway");
        } finally {
            TunnelStats.activeTcp.decrementAndGet();
            activeSockets.remove(remote);
            closeQuietly(remote);
        }
    }

    private void relayBidirectional(Socket client, InputStream clientIn, OutputStream clientOut,
                                    Socket remote, boolean closeClientOnRemoteEof) throws IOException {
        client.setSoTimeout(90000);
        remote.setSoTimeout(90000);
        InputStream remoteIn = remote.getInputStream();
        OutputStream remoteOut = remote.getOutputStream();

        Future<?> rxFuture = relayPool.submit(() -> {
            byte[] buf = new byte[32768];
            try {
                int n;
                while ((n = remoteIn.read(buf)) != -1) {
                    clientOut.write(buf, 0, n);
                    clientOut.flush();
                    TunnelStats.bytesRx.addAndGet(n);
                    TunnelStats.touchActivity();
                }
            } catch (IOException ignored) {
            }
            if (closeClientOnRemoteEof) {
                closeQuietly(client);
            } else {
                try {
                    client.shutdownOutput();
                } catch (IOException ignored) {
                }
            }
        });

        try {
            byte[] buf = new byte[32768];
            try {
                int n;
                while ((n = clientIn.read(buf)) != -1) {
                    remoteOut.write(buf, 0, n);
                    remoteOut.flush();
                    TunnelStats.bytesTx.addAndGet(n);
                    TunnelStats.touchActivity();
                }
            } catch (IOException ignored) {
            }
            try {
                remote.shutdownOutput();
            } catch (IOException ignored) {
            }
            try {
                rxFuture.get();
            } catch (Exception ignored) {
            }
        } finally {
            rxFuture.cancel(true);
        }
    }

    private static void writeStatus(OutputStream out, String status) {
        try {
            String resp = "HTTP/1.1 " + status + "\r\nContent-Length: 0\r\nConnection: close\r\n\r\n";
            out.write(resp.getBytes(StandardCharsets.US_ASCII));
            out.flush();
        } catch (IOException ignored) {
        }
    }

    private boolean checkAuth(String proxyAuth, String headerToken) {
        if (expectedPass == null || expectedPass.isEmpty()) return true;
        if (headerToken != null && Socks5Server.constantTimeEquals(expectedPass, headerToken)) {
            return true;
        }
        if (proxyAuth != null && proxyAuth.toLowerCase(Locale.US).startsWith("basic ")) {
            try {
                String b64 = proxyAuth.substring(6).trim();
                String decoded = new String(Base64.decode(b64, Base64.DEFAULT), StandardCharsets.UTF_8);
                int idx = decoded.indexOf(':');
                if (idx >= 0) {
                    String user = decoded.substring(0, idx);
                    String pass = decoded.substring(idx + 1);
                    return Socks5Server.constantTimeEquals(expectedUser, user)
                            && Socks5Server.constantTimeEquals(expectedPass, pass);
                }
            } catch (Exception ignored) {
            }
        }
        return false;
    }

    private static String readLine(InputStream in) throws IOException {
        ByteArrayOutputStream baos = new ByteArrayOutputStream(128);
        int b;
        boolean gotAny = false;
        while ((b = in.read()) != -1) {
            gotAny = true;
            if (b == '\n') break;
            if (b != '\r') baos.write(b);
            if (baos.size() > 8192) throw new IOException("Header line too long");
        }
        if (!gotAny) return null;
        return baos.toString(StandardCharsets.ISO_8859_1.name());
    }

    private static void closeQuietly(Socket s) {
        if (s != null) {
            try {
                s.close();
            } catch (IOException ignored) {
            }
        }
    }
}
