package com.codexrm.runtime;

import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.os.ParcelFileDescriptor;
import android.os.Process;
import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.Closeable;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.UUID;
import java.util.concurrent.atomic.AtomicBoolean;

/** Carries only the screen RPC protocol, never root process FDs or a TCP endpoint. */
final class PhoneBridge implements Closeable {
    private static final int REQUEST_LIMIT = 32 * 1024;
    private static final int RESPONSE_LIMIT = 192 * 1024;
    private static final byte[] DISCONNECTED = ("{\"ok\":false,\"error\":\"Phone controller disconnected; reconnect local Codex. "
        + "The last action may have run\"}").getBytes(StandardCharsets.UTF_8);
    final String name = "codexrm-phone-" + UUID.randomUUID();
    private final LocalServerSocket server;
    private final InputStream input;
    private final OutputStream output;
    private final AtomicBoolean closed = new AtomicBoolean();
    private volatile LocalSocket active;

    PhoneBridge(ParcelFileDescriptor responses, ParcelFileDescriptor requests) throws IOException {
        server = new LocalServerSocket(name);
        input = new BufferedInputStream(new ParcelFileDescriptor.AutoCloseInputStream(responses));
        output = new ParcelFileDescriptor.AutoCloseOutputStream(requests);
    }

    void start() { new Thread(this::serve, "codex-phone-bridge").start(); }

    private void serve() {
        try {
            while (!closed.get()) {
                try (LocalSocket socket = server.accept()) {
                    active = socket;
                    if (closed.get() || socket.getPeerCredentials().getUid() != Process.myUid()) continue;
                    socket.setSoTimeout(2000);
                    byte[] request;
                    try {
                        request = readLine(new BufferedInputStream(socket.getInputStream()), REQUEST_LIMIT);
                    } catch (IOException badFrame) { continue; }
                    if (request == null) continue;
                    byte[] response;
                    try {
                        writeLine(output, request);
                        response = readLine(input, RESPONSE_LIMIT);
                    } catch (IOException unavailable) { response = null; }
                    if (response == null) {
                        writeLine(socket.getOutputStream(), DISCONNECTED);
                        break;
                    }
                    try { writeLine(socket.getOutputStream(), response); }
                    catch (IOException gone) { /* The caller timed out; don't repeat the action. */ }
                } finally { active = null; }
            }
        } catch (IOException gone) {
            // Connection closed; never log node content or user input.
        } finally { close(); }
    }

    private static byte[] readLine(InputStream source, int limit) throws IOException {
        ByteArrayOutputStream line = new ByteArrayOutputStream();
        int next;
        while ((next = source.read()) != -1) {
            if (next == '\n') return line.toByteArray();
            if (line.size() == limit) throw new IOException("Phone frame too large");
            line.write(next);
        }
        return null;
    }

    private static void writeLine(OutputStream dest, byte[] line) throws IOException {
        dest.write(line);
        dest.write('\n');
        dest.flush();
    }

    @Override public void close() {
        if (!closed.compareAndSet(false, true)) return;
        closeQuietly(server);
        closeQuietly(active);
        closeQuietly(output);
        closeQuietly(input);
    }

    static void closeQuietly(Closeable value) {
        if (value != null) try { value.close(); } catch (IOException ignored) {}
    }
}
