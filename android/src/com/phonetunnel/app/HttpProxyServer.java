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
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

public final class HttpProxyServer {
    private static final String TAG = "PhoneTunnel.HTTP";

    private final int port;
    private final String expectedUser;
    private final String expectedPass;
    private final ThreadPoolExecutor pool;
    private volatile boolean running = false;
    private ServerSocket serverSocket;

    public HttpProxyServer(int port, String expectedUser, String expectedPass) {
        this.port = port;
        this.expectedUser = expectedUser;
        this.expectedPass = expectedPass;
        this.pool = new ThreadPoolExecutor(
                4, 192, 15L, TimeUnit.SECONDS,
                new SynchronousQueue<>(),
                new ThreadPoolExecutor.CallerRunsPolicy());
        this.pool.allowCoreThreadTimeOut(true);
    }

    public void start() throws IOException {
        serverSocket = new ServerSocket();
        serverSocket.setReuseAddress(true);
        serverSocket.bind(new InetSocketAddress("0.0.0.0", port), 128);
        running = true;
        pool.execute(() -> {
            while (running) {
                try {
                    Socket client = serverSocket.accept();
                    client.setTcpNoDelay(true);
                    client.setKeepAlive(true);
                    pool.execute(() -> handleClient(client));
                } catch (IOException e) {
                    if (running) {
                        Log.w(TAG, "accept error: " + e.getMessage());
                    }
                }
            }
        });
        Log.i(TAG, "HTTP proxy listening on 0.0.0.0:" + port);
    }

    public void stop() {
        running = false;
        if (serverSocket != null) {
            try {
                serverSocket.close();
            } catch (IOException ignored) {
            }
        }
        pool.shutdownNow();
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
                    if (k.equals("proxy-authorization") || k.equals("authorization")) {
                        proxyAuth = v;
                    } else if (k.equals("x-tunnel-token")) {
                        headerToken = v;
                    }
                }
            }

            boolean isHealthReq = method.equalsIgnoreCase("GET") && target.equals("/health");
            boolean allowLocalNoAuth = !isHealthReq
                    && TunnelStats.hotspotNoAuth.get()
                    && TunnelStats.isPrivateClient(client.getInetAddress());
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

            if (method.equalsIgnoreCase("GET") && target.equals("/health")) {
                sendHealth(out);
                return;
            }

            client.setSoTimeout(0);

            if (method.equalsIgnoreCase("CONNECT")) {
                handleConnect(client, in, out, target);
            } else {
                handlePlainHttp(client, in, out, method, target, version, headers);
            }
        } catch (IOException ignored) {
        } finally {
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

    private void handleConnect(Socket client, InputStream clientIn, OutputStream clientOut, String target) {
        String host;
        int targetPort = 443;
        if (target.startsWith("[")) {
            int endBracket = target.indexOf(']');
            if (endBracket < 0) return;
            host = target.substring(1, endBracket);
            if (endBracket + 2 <= target.length() && target.charAt(endBracket + 1) == ':') {
                targetPort = Integer.parseInt(target.substring(endBracket + 2));
            }
        } else {
            int colon = target.lastIndexOf(':');
            if (colon > 0) {
                host = target.substring(0, colon);
                targetPort = Integer.parseInt(target.substring(colon + 1));
            } else {
                host = target;
            }
        }

        Socket remote = new Socket();
        TunnelStats.activeTcp.incrementAndGet();
        TunnelStats.totalConnections.incrementAndGet();
        try {
            InetAddress resolved = InetAddress.getByName(host);
            remote.setTcpNoDelay(true);
            remote.setKeepAlive(true);
            remote.connect(new InetSocketAddress(resolved, targetPort), 15000);

            clientOut.write("HTTP/1.1 200 Connection Established\r\n\r\n".getBytes(StandardCharsets.US_ASCII));
            clientOut.flush();

            relayBidirectional(client, clientIn, clientOut, remote);
        } catch (IOException e) {
            try {
                clientOut.write("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"
                        .getBytes(StandardCharsets.US_ASCII));
                clientOut.flush();
            } catch (IOException ignored) {
            }
        } finally {
            TunnelStats.activeTcp.decrementAndGet();
            closeQuietly(remote);
        }
    }

    private void handlePlainHttp(Socket client, InputStream clientIn, OutputStream clientOut,
                                 String method, String target, String version, List<String> headers) {
        Socket remote = new Socket();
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
                        String hv = h.substring(5).trim();
                        int c = hv.lastIndexOf(':');
                        if (c > 0) {
                            host = hv.substring(0, c);
                            targetPort = Integer.parseInt(hv.substring(c + 1));
                        } else {
                            host = hv;
                        }
                        break;
                    }
                }
            }
            if (host == null) return;

            InetAddress resolved = InetAddress.getByName(host);
            remote.setTcpNoDelay(true);
            remote.setKeepAlive(true);
            remote.connect(new InetSocketAddress(resolved, targetPort), 15000);

            OutputStream remoteOut = remote.getOutputStream();
            StringBuilder req = new StringBuilder();
            req.append(method).append(" ").append(path).append(" ").append(version).append("\r\n");
            for (String h : headers) {
                String lower = h.toLowerCase(Locale.US);
                if (lower.startsWith("proxy-authorization:") || lower.startsWith("proxy-connection:")) {
                    continue;
                }
                req.append(h).append("\r\n");
            }
            req.append("Connection: close\r\n\r\n");
            byte[] reqBytes = req.toString().getBytes(StandardCharsets.ISO_8859_1);
            remoteOut.write(reqBytes);
            remoteOut.flush();
            TunnelStats.bytesTx.addAndGet(reqBytes.length);

            relayBidirectional(client, clientIn, clientOut, remote);
        } catch (Exception e) {
            try {
                clientOut.write("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"
                        .getBytes(StandardCharsets.US_ASCII));
                clientOut.flush();
            } catch (IOException ignored) {
            }
        } finally {
            TunnelStats.activeTcp.decrementAndGet();
            closeQuietly(remote);
        }
    }

    private void relayBidirectional(Socket client, InputStream clientIn, OutputStream clientOut, Socket remote)
            throws IOException {
        client.setSoTimeout(90000);
        remote.setSoTimeout(90000);
        InputStream remoteIn = remote.getInputStream();
        OutputStream remoteOut = remote.getOutputStream();

        java.util.concurrent.Future<?> rxFuture = pool.submit(() -> {
            byte[] buf = new byte[32768];
            try {
                int n;
                while ((n = remoteIn.read(buf)) != -1) {
                    clientOut.write(buf, 0, n);
                    clientOut.flush();
                    TunnelStats.bytesRx.addAndGet(n);
                }
            } catch (IOException ignored) {
            }
            try {
                client.shutdownOutput();
            } catch (IOException ignored) {
            }
        });

        byte[] buf = new byte[32768];
        try {
            int n;
            while ((n = clientIn.read(buf)) != -1) {
                remoteOut.write(buf, 0, n);
                remoteOut.flush();
                TunnelStats.bytesTx.addAndGet(n);
            }
        } catch (IOException ignored) {
        }
        try {
            remote.shutdownOutput();
        } catch (IOException ignored) {
        }
        try {
            rxFuture.get(3, java.util.concurrent.TimeUnit.SECONDS);
        } catch (Exception ignored) {
            rxFuture.cancel(true);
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
