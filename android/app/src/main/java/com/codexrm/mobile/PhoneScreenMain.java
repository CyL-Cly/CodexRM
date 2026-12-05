package com.codexrm.mobile;

import android.accessibilityservice.AccessibilityServiceInfo;
import android.annotation.SuppressLint;
import android.app.UiAutomation;
import android.content.ComponentName;
import android.content.Context;
import android.content.ContextWrapper;
import android.content.Intent;
import android.content.pm.ActivityInfo;
import android.content.pm.ResolveInfo;
import android.content.res.Resources;
import android.graphics.ImageFormat;
import android.graphics.Rect;
import android.hardware.display.DisplayManager;
import android.hardware.display.VirtualDisplay;
import android.media.Image;
import android.media.ImageReader;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.Looper;
import android.os.Process;
import android.os.SystemClock;
import android.view.Display;
import android.view.InputDevice;
import android.view.InputEvent;
import android.view.KeyEvent;
import android.view.accessibility.AccessibilityNodeInfo;
import android.view.accessibility.AccessibilityWindowInfo;
import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.regex.Pattern;
import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

/** Standalone app_process entry point. Its only input is a bounded JSON line protocol on stdin. */
@SuppressLint({"PrivateApi", "DiscouragedPrivateApi"})
public final class PhoneScreenMain implements AutoCloseable {
    private static final int WIDTH = 720, HEIGHT = 1280, DPI = 240;
    private static final int MAX_VISITS = 500, MAX_NODES = 260, MAX_TREE_CHARS = 44 * 1024;
    private static final int REQUEST_LIMIT = 32 * 1024;
    private static final int TRUSTED = 1 << 10, DESTROY_ON_REMOVAL = 1 << 8;
    private static final int OWN_DISPLAY_GROUP = 1 << 11, ALWAYS_UNLOCKED = 1 << 12;
    private static final int NOT_ACCESSIBILITY_TOOL = 1 << 2;
    private static final int OWN_FOCUS = 1 << 14, STEAL_TOP_FOCUS_DISABLED = 1 << 16;
    private static final Pattern PACKAGE = Pattern.compile("[A-Za-z][A-Za-z0-9_]*(\\.[A-Za-z][A-Za-z0-9_]*)+");
    private static final Map<String, Integer> NODE_ACTIONS = Map.of(
        "click", AccessibilityNodeInfo.ACTION_CLICK, "long_click", AccessibilityNodeInfo.ACTION_LONG_CLICK,
        "set_text", AccessibilityNodeInfo.ACTION_SET_TEXT, "scroll_forward", AccessibilityNodeInfo.ACTION_SCROLL_FORWARD,
        "scroll_backward", AccessibilityNodeInfo.ACTION_SCROLL_BACKWARD);
    private final HandlerThread callbacks = new HandlerThread("codex-phone-ui-callbacks");
    private final HandlerThread frames = new HandlerThread("codex-phone-discard-frames");
    private final Map<String, ScreenNode> nodes = new HashMap<>();
    private VirtualDisplay display;
    private ImageReader sink;
    private UiAutomation automation;
    private int displayId = Display.INVALID_DISPLAY;
    private String generation;
    private int visits, treeChars;
    private boolean truncated;

    public static void main(String[] unused) {
        if (Process.myUid() != 0) System.exit(1);
        try (PhoneScreenMain screen = new PhoneScreenMain()) {
            screen.serve();
        } catch (Exception | LinkageError failure) {
            // No node content, package output, text, or exception data in stderr.
        }
        System.exit(0);
    }

    private void serve() throws IOException, JSONException {
        var watchdog = Executors.newSingleThreadScheduledExecutor();
        try (var input = new BufferedInputStream(System.in)) {
            String line;
            while ((line = readLine(input, REQUEST_LIMIT)) != null) {
                var deadline = watchdog.schedule(() -> Process.killProcess(Process.myPid()), 27, TimeUnit.SECONDS);
                try {
                    JSONObject result;
                    try { result = handle(new JSONObject(line)); }
                    catch (JSONException badRequest) { result = error("Invalid screen request"); }
                    catch (Exception | LinkageError unavailable) {
                        releaseDisplay();
                        result = error("Virtual screen or accessibility unavailable on this ROM. No primary-screen fallback; the last action may have run");
                    }
                    System.out.println(result.toString());
                    System.out.flush();
                    if (System.out.checkError()) break;
                } finally { deadline.cancel(false); }
            }
        } finally {
            // Binder death also releases the display and UiAutomation registration if cleanup hangs.
            watchdog.schedule(() -> Process.killProcess(Process.myPid()), 4, TimeUnit.SECONDS);
            watchdog.shutdown();
        }
    }

    private JSONObject handle(JSONObject request) throws Exception {
        String action = request.getString("action");
        String pkg = request.optString("package", "");
        String id = request.optString("nodeId", "");
        String text = request.optString("text", "");
        Integer nodeAction = NODE_ACTIONS.get(action);
        switch (action) {
            case "state", "back" -> { if (request.length() != 1) return error("Unexpected arguments"); }
            case "launch" -> {
                if (request.length() != 2 || pkg.length() > 200 || !PACKAGE.matcher(pkg).matches() ||
                        pkg.equals("com.codexrm.runtime") || pkg.startsWith("com.codexrm.mobile")) {
                    return error("A launcher package other than CodexRM is required");
                }
            }
            default -> {
                boolean settingText = "set_text".equals(action);
                if (nodeAction == null || id.isEmpty() || id.length() > 64 || request.length() != (settingText ? 3 : 2) ||
                        (settingText && (!(request.opt("text") instanceof String) || text.length() > 4096))) {
                    return error("Invalid node action arguments");
                }
            }
        }
        ensureDisplay();
        String problem = null;
        if ("launch".equals(action)) {
            ActivityInfo entry = resolveLauncher(pkg);
            if (entry == null) problem = "Could not verify an exported launcher for this package; nothing was launched";
            else if (!canLaunchInNewTask(entry.launchMode, entry.documentLaunchMode)) {
                problem = "This launcher cannot guarantee a separate virtual-screen task; nothing was launched";
            } else if (!launch(new ComponentName(entry.packageName, entry.name))) {
                problem = "The package could not launch on this virtual screen";
            }
        } else if ("back".equals(action)) {
            if (!sendBack()) problem = "Back was not accepted by the virtual display";
        } else if (nodeAction != null) {
            ScreenNode selected = nodes.get(id);
            if (selected == null || !isCurrent(selected)) {
                problem = "Node is stale or no longer on the virtual screen; use a fresh node ID";
            } else {
                AccessibilityNodeInfo node = selected.info();
                if (!supports(node, nodeAction)) problem = "The node does not support this action";
                else {
                    Bundle args = null;
                    if (nodeAction == AccessibilityNodeInfo.ACTION_SET_TEXT) {
                        args = new Bundle();
                        args.putCharSequence(AccessibilityNodeInfo.ACTION_ARGUMENT_SET_TEXT_CHARSEQUENCE, text);
                    }
                    if (!node.performAction(nodeAction, args)) problem = "The app rejected the node action";
                }
            }
        }
        if (!"state".equals(action)) {
            SystemClock.sleep("launch".equals(action) ? 350 : 180);
        }
        JSONObject result = snapshot();
        if ("launch".equals(action) && problem == null && !hasPackage(result.getJSONArray("windows"), pkg)) {
            problem = "Launch did not expose this package on the virtual display; check state before retrying";
        }
        if (problem != null) result.put("ok", false).put("error", problem);
        return result;
    }

    @SuppressWarnings("deprecation")
    private void ensureDisplay() throws Exception {
        if (display != null && display.getDisplay().isValid() && automation != null) return;
        releaseDisplay();
        if (Looper.getMainLooper() == null) Looper.prepareMainLooper();
        if (callbacks.getState() == Thread.State.NEW) callbacks.start();
        if (frames.getState() == Thread.State.NEW) frames.start();
        Handler handler = new Handler(callbacks.getLooper());
        Context context = new ContextWrapper(null) {
            @Override public String getPackageName() { return "com.android.shell"; }
            @Override public String getOpPackageName() { return getPackageName(); }
            @Override public int getDeviceId() { return 0; }
            @Override public Resources getResources() { return Resources.getSystem(); }
            @Override public Looper getMainLooper() { return callbacks.getLooper(); }
        };
        var manager = DisplayManager.class.getConstructor(Context.class).newInstance(context);
        // This is only a compositor sink. No plane, bitmap or pixel is ever read or exported.
        sink = ImageReader.newInstance(WIDTH, HEIGHT, ImageFormat.PRIVATE, 3);
        sink.setOnImageAvailableListener(reader -> {
            try (Image discard = reader.acquireLatestImage()) { /* release buffer */ }
            catch (IllegalStateException closed) { /* shutting down */ }
        }, new Handler(frames.getLooper()));
        // AOSP excludes private virtual displays from accessibility window tracking.
        int flags = DisplayManager.VIRTUAL_DISPLAY_FLAG_PUBLIC | DisplayManager.VIRTUAL_DISPLAY_FLAG_OWN_CONTENT_ONLY
            | TRUSTED | DESTROY_ON_REMOVAL;
        if (Build.VERSION.SDK_INT >= 33) flags |= OWN_DISPLAY_GROUP | ALWAYS_UNLOCKED;
        if (Build.VERSION.SDK_INT >= 34) flags |= OWN_FOCUS;
        if (Build.VERSION.SDK_INT >= 35) flags |= STEAL_TOP_FOCUS_DISABLED;
        display = manager.createVirtualDisplay("CodexRM-Phone", WIDTH, HEIGHT, DPI, sink.getSurface(), flags, null, handler);
        if (display == null || display.getDisplay().getDisplayId() <= Display.DEFAULT_DISPLAY) {
            throw new IOException("Virtual display not available");
        }
        displayId = display.getDisplay().getDisplayId();
        Class<?> iface = Class.forName("android.app.IUiAutomationConnection");
        Object connection = Class.forName("android.app.UiAutomationConnection").getConstructor().newInstance();
        // The Looper overload exists from Android 11 through Android 17; only query our own display ID.
        automation = UiAutomation.class.getConstructor(Looper.class, iface).newInstance(callbacks.getLooper(), connection);
        int automationFlags = UiAutomation.FLAG_DONT_SUPPRESS_ACCESSIBILITY_SERVICES;
        if (Build.VERSION.SDK_INT >= 34) automationFlags |= NOT_ACCESSIBILITY_TOOL;
        UiAutomation.class.getMethod("connect", int.class).invoke(automation, automationFlags);
        var service = automation.getServiceInfo();
        service.flags |= AccessibilityServiceInfo.FLAG_RETRIEVE_INTERACTIVE_WINDOWS;
        automation.setServiceInfo(service);
    }

    private static ActivityInfo resolveLauncher(String pkg) {
        // app_process has no application Context. Read ActivityInfo from the package manager for
        // the same user as the launch. Never fall back to an unchecked package-only start.
        Intent intent = new Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER).setPackage(pkg);
        try {
            Object pm = Class.forName("android.app.ActivityThread").getMethod("getPackageManager").invoke(null);
            Class<?> contract = Class.forName("android.content.pm.IPackageManager");
            if (pm == null) return null;
            ResolveInfo resolved;
            if (Build.VERSION.SDK_INT >= 33) {
                resolved = (ResolveInfo) contract.getMethod("resolveIntent", Intent.class, String.class, long.class, int.class)
                    .invoke(pm, intent, null, 0L, 0);
            } else {
                resolved = (ResolveInfo) contract.getMethod("resolveIntent", Intent.class, String.class, int.class, int.class)
                    .invoke(pm, intent, null, 0, 0);
            }
            ActivityInfo entry = resolved == null ? null : resolved.activityInfo;
            return entry != null && entry.exported && pkg.equals(entry.packageName) && entry.name != null ? entry : null;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError unavailable) {
            return null;
        }
    }

    static boolean canLaunchInNewTask(int launchMode, int documentLaunchMode) {
        // Android still looks for an existing singleTask/singleInstance task with MULTIPLE_TASK;
        // documentLaunchMode=never can strip MULTIPLE_TASK even for a standard activity.
        return (launchMode == ActivityInfo.LAUNCH_MULTIPLE || launchMode == ActivityInfo.LAUNCH_SINGLE_TOP) &&
            (documentLaunchMode == ActivityInfo.DOCUMENT_LAUNCH_NONE ||
             documentLaunchMode == ActivityInfo.DOCUMENT_LAUNCH_INTO_EXISTING ||
             documentLaunchMode == ActivityInfo.DOCUMENT_LAUNCH_ALWAYS);
    }

    private boolean launch(ComponentName component) throws IOException, InterruptedException {
        // Launch exactly the component whose task policy was checked, not a second implicit resolution.
        int flags = Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_MULTIPLE_TASK;
        var proc = new ProcessBuilder("/system/bin/am", "start-activity", "-W", "--user", "0", "--display",
            Integer.toString(displayId), "-f", "0x" + Integer.toHexString(flags), "-a", Intent.ACTION_MAIN, "-c",
            Intent.CATEGORY_LAUNCHER, "-n", component.flattenToShortString()).redirectErrorStream(true).start();
        try {
            if (!proc.waitFor(8, TimeUnit.SECONDS)) return false;
            byte[] buffer = new byte[4096];
            int position = 0;
            try (InputStream commands = proc.getInputStream()) {
                while (position < buffer.length) {
                    int count = commands.read(buffer, position, buffer.length - position);
                    if (count < 0) break;
                    position += count;
                }
            }
            String output = new String(buffer, 0, position, StandardCharsets.UTF_8);
            return proc.exitValue() == 0 && output.contains("Status: ok") && !output.contains("Error:");
        } finally { proc.destroyForcibly(); }
    }

    private static boolean hasPackage(JSONArray windows, String pkg) throws JSONException {
        for (int i = 0; i < windows.length(); i++) {
            if (pkg.equals(windows.getJSONObject(i).optString("package"))) return true;
        }
        return false;
    }

    private boolean sendBack() throws Exception {
        if (displayId <= Display.DEFAULT_DISPLAY || !display.getDisplay().isValid() || windows() == null) return false;
        long now = SystemClock.uptimeMillis();
        var setDisplayId = InputEvent.class.getMethod("setDisplayId", int.class);
        var down = new KeyEvent(now, now, KeyEvent.ACTION_DOWN, KeyEvent.KEYCODE_BACK, 0, 0, -1, 0, 0, InputDevice.SOURCE_KEYBOARD);
        var up = KeyEvent.changeAction(down, KeyEvent.ACTION_UP);
        setDisplayId.invoke(down, displayId);
        setDisplayId.invoke(up, displayId);
        boolean pressed = automation.injectInputEvent(down, true);
        return automation.injectInputEvent(up, true) && pressed;
    }

    private List<AccessibilityWindowInfo> windows() {
        return automation.getWindowsOnAllDisplays().get(displayId);
    }

    private boolean isCurrent(ScreenNode selected) throws JSONException {
        List<AccessibilityWindowInfo> windows = windows();
        boolean present = false;
        if (windows != null) for (var window : windows) {
            // Do not activate controls underneath a newly opened dialog or on a different display.
            if (window.getId() == selected.info().getWindowId()) {
                present = true;
                break;
            }
            if (window.getType() == AccessibilityWindowInfo.TYPE_APPLICATION || window.isActive()) break;
        }
        return present && selected.info().refresh() && selected.info().isVisibleToUser() &&
            selected.fingerprint().equals(fingerprint(selected.info()));
    }

    private JSONObject snapshot() throws JSONException {
        clearNodes();
        generation = UUID.randomUUID().toString();
        visits = 0;
        treeChars = 0;
        truncated = false;
        JSONArray tree = new JSONArray();
        JSONArray visibleWindows = new JSONArray();
        List<AccessibilityWindowInfo> windows = windows();
        if (windows != null) for (var window : windows) {
            AccessibilityNodeInfo root = window.getRoot();
            if (root == null) continue;
            String pkg = clamp(root.getPackageName(), 200);
            visibleWindows.put(new JSONObject().put("id", window.getId()).put("package", pkg)
                .put("active", window.isActive()).put("focused", window.isFocused()));
            collect(root, null, 0, tree);
        }
        return new JSONObject().put("ok", true).put("displayId", displayId).put("windows", visibleWindows)
            .put("nodes", tree).put("truncated", truncated);
    }

    @SuppressWarnings("deprecation")
    private void collect(AccessibilityNodeInfo node, String parent, int depth, JSONArray result) throws JSONException {
        boolean retained = false;
        try {
            if (++visits > MAX_VISITS || depth > 28 || result.length() >= MAX_NODES || treeChars >= MAX_TREE_CHARS) {
                truncated = true;
                return;
            }
            String id = parent;
            if (node.isVisibleToUser()) {
                JSONObject info = nodeFields(node);
                JSONArray actions = new JSONArray();
                for (var action : NODE_ACTIONS.entrySet()) if (supports(node, action.getValue())) actions.put(action.getKey());
                if (actions.length() > 0 || info.has("text") || info.has("description") || info.has("resourceId")
                        || info.has("stateDescription") || node.isCheckable() || node.isPassword() || node.isEditable()) {
                    id = generation + ":" + result.length();
                    info.put("nodeId", id).put("windowId", node.getWindowId()).put("actions", actions);
                    if (parent != null) info.put("parentId", parent);
                    int size = info.toString().length();
                    if (treeChars + size > MAX_TREE_CHARS) { truncated = true; return; }
                    treeChars += size;
                    result.put(info);
                    nodes.put(id, new ScreenNode(node, fingerprint(node)));
                    retained = true;
                }
            }
            for (int i = 0; i < node.getChildCount(); i++) {
                if (visits >= MAX_VISITS || result.length() >= MAX_NODES || treeChars >= MAX_TREE_CHARS) { truncated = true; break; }
                var child = node.getChild(i);
                if (child != null) collect(child, id, depth + 1, result);
            }
        } finally { if (!retained) node.recycle(); }
    }

    private static JSONObject nodeFields(AccessibilityNodeInfo node) throws JSONException {
        var result = new JSONObject().put("class", clamp(node.getClassName(), 140)).put("enabled", node.isEnabled());
        if (node.isPassword()) result.put("password", true);
        else {
            add(result, "text", node.getText(), 260);
            add(result, "description", node.getContentDescription(), 260);
            if (node.isEditable()) add(result, "hint", node.getHintText(), 160);
            add(result, "stateDescription", node.getStateDescription(), 160);
        }
        add(result, "resourceId", node.getViewIdResourceName(), 180);
        if (node.isCheckable()) result.put("checked", node.isChecked());
        if (node.isSelected()) result.put("selected", true);
        if (node.isEditable()) result.put("editable", true);
        if (node.isFocused()) result.put("focused", true);
        return result;
    }

    private static boolean supports(AccessibilityNodeInfo node, int action) {
        return node.isEnabled() && !node.isPassword() && (node.getActions() & action) != 0 &&
            (action != AccessibilityNodeInfo.ACTION_SET_TEXT || node.isEditable());
    }

    private static String fingerprint(AccessibilityNodeInfo node) throws JSONException {
        Rect rect = new Rect();
        node.getBoundsInScreen(rect);
        return nodeFields(node).put("bounds", rect.flattenToString()).put("actions", node.getActions()).toString();
    }

    private static void add(JSONObject target, String key, CharSequence text, int max) throws JSONException {
        if (text != null && text.length() > 0) target.put(key, clamp(text, max));
    }

    private static String clamp(CharSequence text, int max) {
        if (text == null) return "";
        int end = Math.min(text.length(), max);
        if (end > 0 && end < text.length() && Character.isHighSurrogate(text.charAt(end - 1))) end--;
        return text.subSequence(0, end).toString();
    }

    private static JSONObject error(String message) throws JSONException {
        return new JSONObject().put("ok", false).put("error", message);
    }

    static String readLine(InputStream input, int limit) throws IOException {
        ByteArrayOutputStream bytes = new ByteArrayOutputStream();
        for (int next; (next = input.read()) != -1;) {
            if (next == '\n') return bytes.toString("UTF-8");
            if (bytes.size() == limit) throw new IOException("Phone request too large");
            bytes.write(next);
        }
        return null;
    }

    @SuppressWarnings("deprecation")
    private void clearNodes() {
        for (ScreenNode node : nodes.values()) node.info().recycle();
        nodes.clear();
    }

    private void releaseDisplay() {
        clearNodes();
        displayId = Display.INVALID_DISPLAY;
        if (display != null) {
            display.release();
            display = null;
        }
        if (sink != null) {
            sink.close();
            sink = null;
        }
        if (automation != null) {
            try { UiAutomation.class.getMethod("disconnect").invoke(automation); }
            catch (ReflectiveOperationException ignored) {}
            automation = null;
        }
    }

    @Override public void close() {
        try { releaseDisplay(); }
        finally { callbacks.quitSafely(); frames.quitSafely(); }
    }

    private record ScreenNode(AccessibilityNodeInfo info, String fingerprint) {}
}
