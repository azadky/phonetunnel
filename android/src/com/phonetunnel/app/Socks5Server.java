package com.phonetunnel.app;

import android.util.Log;

import java.io.BufferedInputStream;
import java.io.BufferedOutputStream;
import java.io.DataInputStream;
import java.io.DataOutputStream;
import java.io.EOFException;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.DatagramPacket;
import java.net.DatagramSocket;
import java.net.Inet6Address;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.Future;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.SynchronousQueue;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

public final class Socks5Server {
    private static final String TAG = "PhoneTunnel.SOCKS5";
    private static final int CMD_CONNECT = 0x01;
    private static final int CMD_UDP_OVER_TCP = 0xF3;

    private final int port;
    private final String expectedUser;
    private final String expectedPass;
    private final ThreadPoolExecutor clientPool;
    private final ThreadPoolExecutor relayPool;
    private final Set<Socket> activeSockets = ConcurrentHashMap.newKeySet();
    private volatile boolean running = false;
    private ServerSocket serverSocket;
    private Thread acceptThread;

    public Socks5Server(int port, String expectedUser, String expectedPass) {
        this.port = port;
        this.expectedUser = expectedUser;
        this.expectedPass = expectedPass;
        this.clientPool = new ThreadPoolExecutor(
                4, 160, 15L, TimeUnit.SECONDS,
                new SynchronousQueue<>(),
                new ThreadPoolExecutor.AbortPolicy());
        this.clientPool.allowCoreThreadTimeOut(true);
        this.relayPool = new ThreadPoolExecutor(
                4, 160, 15L, TimeUnit.SECONDS,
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
        }, "pt-socks5-accept");
        acceptThread.setDaemon(true);
        acceptThread.start();
        Log.i(TAG, "SOCKS5 listening on 0.0.0.0:" + port);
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
            TunnelStats.touchActivity();
            client.setSoTimeout(15000);
            DataInputStream in = new DataInputStream(new BufferedInputStream(client.getInputStream(), 32768));
            DataOutputStream out = new DataOutputStream(new BufferedOutputStream(client.getOutputStream(), 32768));

            int ver = in.readUnsignedByte();
            if (ver != 0x05) {
                return;
            }
            int nMethods = in.readUnsignedByte();
            byte[] methods = new byte[nMethods];
            in.readFully(methods);

            boolean supportsUserPass = false;
            boolean supportsNoAuth = false;
            for (byte m : methods) {
                int mv = m & 0xFF;
                if (mv == 0x02) supportsUserPass = true;
                if (mv == 0x00) supportsNoAuth = true;
            }

            boolean requireAuth = expectedPass != null && !expectedPass.isEmpty();
            boolean allowLocalNoAuth = TunnelStats.hotspotNoAuth.get()
                    && TunnelStats.isHotspotOrLoopbackClient(client.getInetAddress());

            if ((!requireAuth || allowLocalNoAuth) && supportsNoAuth) {
                out.write(new byte[]{0x05, 0x00});
                out.flush();
            } else if (requireAuth && supportsUserPass) {
                out.write(new byte[]{0x05, 0x02});
                out.flush();

                int authVer = in.readUnsignedByte();
                if (authVer != 0x01) {
                    out.write(new byte[]{0x01, 0x01});
                    out.flush();
                    return;
                }
                int uLen = in.readUnsignedByte();
                byte[] uBytes = new byte[uLen];
                in.readFully(uBytes);
                int pLen = in.readUnsignedByte();
                byte[] pBytes = new byte[pLen];
                in.readFully(pBytes);

                boolean userOk = constantTimeEquals(expectedUser, new String(uBytes, StandardCharsets.UTF_8));
                boolean passOk = constantTimeEquals(expectedPass, new String(pBytes, StandardCharsets.UTF_8));
                if (!userOk || !passOk) {
                    out.write(new byte[]{0x01, 0x01});
                    out.flush();
                    return;
                }
                out.write(new byte[]{0x01, 0x00});
                out.flush();
            } else {
                out.write(new byte[]{0x05, (byte) 0xFF});
                out.flush();
                return;
            }

            int reqVer = in.readUnsignedByte();
            int cmd = in.readUnsignedByte();
            in.readUnsignedByte(); // RSV
            int atyp = in.readUnsignedByte();

            if (reqVer != 0x05) {
                sendReply(out, 0x01);
                return;
            }

            String targetHost;
            if (atyp == 0x01) {
                byte[] addr = new byte[4];
                in.readFully(addr);
                targetHost = InetAddress.getByAddress(addr).getHostAddress();
            } else if (atyp == 0x03) {
                int len = in.readUnsignedByte();
                byte[] hostBytes = new byte[len];
                in.readFully(hostBytes);
                targetHost = new String(hostBytes, StandardCharsets.UTF_8);
            } else if (atyp == 0x04) {
                byte[] addr = new byte[16];
                in.readFully(addr);
                targetHost = InetAddress.getByAddress(addr).getHostAddress();
            } else {
                sendReply(out, 0x08);
                return;
            }
            int targetPort = in.readUnsignedShort();

            if (cmd == CMD_CONNECT) {
                handleTcpConnect(client, in, out, targetHost, targetPort);
            } else if (cmd == CMD_UDP_OVER_TCP) {
                handleUdpOverTcp(client, in, out);
            } else {
                sendReply(out, 0x07);
            }
        } catch (IOException ignored) {
        } finally {
            activeSockets.remove(client);
            closeQuietly(client);
        }
    }

    private void handleTcpConnect(Socket client, InputStream clientIn, DataOutputStream clientOut,
                                  String targetHost, int targetPort) {
        Socket remote = new Socket();
        activeSockets.add(remote);
        TunnelStats.activeTcp.incrementAndGet();
        TunnelStats.totalConnections.incrementAndGet();
        Future<?> rxFuture = null;
        try {
            InetAddress resolved = TunnelStats.resolvePreferIPv4(targetHost);
            if (TunnelStats.isBlockedTarget(resolved)) {
                sendReply(clientOut, 0x02);
                return;
            }
            remote.setTcpNoDelay(true);
            remote.setKeepAlive(true);
            remote.setSoTimeout(90000);
            client.setSoTimeout(90000);
            remote.connect(new InetSocketAddress(resolved, targetPort), 12000);

            sendReply(clientOut, 0x00);

            InputStream remoteIn = remote.getInputStream();
            OutputStream remoteOut = remote.getOutputStream();

            rxFuture = relayPool.submit(() -> {
                pipe(remoteIn, clientOut, false);
                try {
                    client.shutdownOutput();
                } catch (IOException ignored) {
                }
            });

            pipe(clientIn, remoteOut, true);
            try {
                remote.shutdownOutput();
            } catch (IOException ignored) {
            }

            try {
                rxFuture.get();
            } catch (Exception ignored) {
            }
        } catch (RejectedExecutionException rex) {
            try {
                sendReply(clientOut, 0x01);
            } catch (IOException ignored) {
            }
        } catch (IOException e) {
            try {
                sendReply(clientOut, 0x05);
            } catch (IOException ignored) {
            }
        } finally {
            if (rxFuture != null) {
                rxFuture.cancel(true);
            }
            TunnelStats.activeTcp.decrementAndGet();
            activeSockets.remove(remote);
            closeQuietly(remote);
        }
    }

    private void handleUdpOverTcp(Socket client, DataInputStream clientIn, DataOutputStream clientOut) {
        DatagramSocket udp = null;
        TunnelStats.activeUdp.incrementAndGet();
        TunnelStats.totalConnections.incrementAndGet();
        final Object outLock = new Object();
        Future<?> recvFuture = null;
        try {
            udp = new DatagramSocket();
            udp.setSoTimeout(35000);
            client.setSoTimeout(35000);
            final DatagramSocket udpSock = udp;
            sendReply(clientOut, 0x00);

            recvFuture = relayPool.submit(() -> {
                byte[] buf = new byte[65535];
                DatagramPacket pkt = new DatagramPacket(buf, buf.length);
                try {
                    while (!udpSock.isClosed() && !client.isClosed()) {
                        pkt.setLength(buf.length);
                        udpSock.receive(pkt);
                        InetAddress src = pkt.getAddress();
                        int srcPort = pkt.getPort();
                        int dataLen = pkt.getLength();
                        byte[] addrBytes = src.getAddress();
                        byte atyp = (src instanceof Inet6Address) ? (byte) 0x04 : (byte) 0x01;
                        int frameLen = 1 + addrBytes.length + 2 + dataLen;
                        if (frameLen > 65535) continue;

                        synchronized (outLock) {
                            clientOut.writeShort(frameLen);
                            clientOut.writeByte(atyp);
                            clientOut.write(addrBytes);
                            clientOut.writeShort(srcPort);
                            clientOut.write(buf, 0, dataLen);
                            clientOut.flush();
                        }
                        TunnelStats.bytesRx.addAndGet(dataLen);
                        TunnelStats.touchActivity();
                    }
                } catch (IOException ignored) {
                } finally {
                    closeQuietly(client);
                }
            });

            byte[] frameBuf = new byte[65535];
            while (!client.isClosed() && !udp.isClosed()) {
                int frameLen;
                try {
                    frameLen = clientIn.readUnsignedShort();
                } catch (EOFException eof) {
                    break;
                }
                if (frameLen == 0) {
                    synchronized (outLock) {
                        clientOut.writeShort(0);
                        clientOut.flush();
                    }
                    continue;
                }
                clientIn.readFully(frameBuf, 0, frameLen);

                int idx = 0;
                if (frameLen < 4) continue;
                int atyp = frameBuf[idx++] & 0xFF;
                InetAddress dstAddr;
                if (atyp == 0x01) {
                    if (idx + 4 + 2 > frameLen) continue;
                    byte[] addr = new byte[4];
                    System.arraycopy(frameBuf, idx, addr, 0, 4);
                    idx += 4;
                    dstAddr = InetAddress.getByAddress(addr);
                } else if (atyp == 0x03) {
                    int hLen = frameBuf[idx++] & 0xFF;
                    if (idx + hLen + 2 > frameLen) continue;
                    String host = new String(frameBuf, idx, hLen, StandardCharsets.UTF_8);
                    idx += hLen;
                    dstAddr = TunnelStats.resolvePreferIPv4(host);
                } else if (atyp == 0x04) {
                    if (idx + 16 + 2 > frameLen) continue;
                    byte[] addr = new byte[16];
                    System.arraycopy(frameBuf, idx, addr, 0, 16);
                    idx += 16;
                    dstAddr = InetAddress.getByAddress(addr);
                } else {
                    continue;
                }
                if (TunnelStats.isBlockedTarget(dstAddr)) {
                    continue;
                }
                int dstPort = ((frameBuf[idx++] & 0xFF) << 8) | (frameBuf[idx++] & 0xFF);
                int payloadLen = frameLen - idx;
                if (payloadLen < 0) continue;

                DatagramPacket outPkt = new DatagramPacket(frameBuf, idx, payloadLen, dstAddr, dstPort);
                udp.send(outPkt);
                TunnelStats.bytesTx.addAndGet(payloadLen);
                TunnelStats.touchActivity();
            }
        } catch (RejectedExecutionException | IOException ignored) {
        } finally {
            TunnelStats.activeUdp.decrementAndGet();
            if (udp != null) {
                udp.close();
            }
            if (recvFuture != null) {
                recvFuture.cancel(true);
            }
            closeQuietly(client);
        }
    }

    private static void pipe(InputStream in, OutputStream out, boolean isTx) {
        byte[] buf = new byte[32768];
        try {
            int n;
            while ((n = in.read(buf)) != -1) {
                out.write(buf, 0, n);
                out.flush();
                if (isTx) {
                    TunnelStats.bytesTx.addAndGet(n);
                } else {
                    TunnelStats.bytesRx.addAndGet(n);
                }
                TunnelStats.touchActivity();
            }
        } catch (IOException ignored) {
        }
    }

    private static void sendReply(DataOutputStream out, int rep) throws IOException {
        out.write(new byte[]{
                0x05, (byte) rep, 0x00, 0x01,
                0x00, 0x00, 0x00, 0x00,
                0x00, 0x00
        });
        out.flush();
    }

    public static boolean constantTimeEquals(String a, String b) {
        if (a == null || b == null) return false;
        return MessageDigest.isEqual(
                a.getBytes(StandardCharsets.UTF_8),
                b.getBytes(StandardCharsets.UTF_8));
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
