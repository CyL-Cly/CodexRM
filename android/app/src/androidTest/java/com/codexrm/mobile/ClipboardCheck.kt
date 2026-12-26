package com.codexrm.mobile

import android.app.Instrumentation
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Intent
import android.os.SystemClock
import android.view.accessibility.AccessibilityNodeInfo
import java.util.concurrent.atomic.AtomicReference

/** Requires an isolated mock LAN Agent that replies to "mobile-测试" with "desktop-测试" after 3s. */
internal object ClipboardCheck {
    fun run(test: Instrumentation, device: Device, kernelSu: Boolean = false): String {
        val context = test.targetContext
        check(context.packageName.endsWith(".p2pqa"))
        val store = DeviceStore(context)
        store.legacySystemWarningShown = true
        store.save(listOf(device))
        store.selectedId = device.agentId
        check(!store.syncClipboard(device.clientId))
        check(!store.rootClipboard(device.clientId))
        context.getSharedPreferences("feature_prompts", 0).edit().remove("lan_clipboard").remove("qa").commit()
        fun <T> ui(block: () -> T): T {
            val result = AtomicReference<Result<T>>()
            test.runOnMainSync { result.set(runCatching(block)) }
            return result.get().getOrThrow()
        }
        fun await(label: String, condition: () -> Boolean) {
            val end = SystemClock.elapsedRealtime() + 20_000
            while (!condition()) {
                check(SystemClock.elapsedRealtime() < end) { "Timeout waiting for $label" }
                SystemClock.sleep(100)
            }
        }
        fun find(label: String): AccessibilityNodeInfo? {
            val queue = ArrayDeque<AccessibilityNodeInfo>()
            test.uiAutomation.rootInActiveWindow?.let(queue::add)
            while (queue.isNotEmpty()) {
                val node = queue.removeFirst()
                if (node.text?.toString() == label) return node
                for (i in 0 until node.childCount) node.getChild(i)?.let(queue::add)
            }
            return null
        }
        val intent = Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
        val screen = test.startActivitySync(intent) as MainActivity
        val field = MainActivity::class.java.getDeclaredField("client").apply { isAccessible = true }
        fun client() = field.get(screen) as? CodexClient
        val manager = context.getSystemService(ClipboardManager::class.java)
        var old: ClipData? = null
        var changed = false
        var rootStatus = RootClipboardStatus.OFF
        try {
            await("LAN feature prompt") { find("现已支持同步剪贴板功能") != null }
            check(find("不感兴趣") != null)
            check(ui { client()?.syncingClipboard == false })
            fun click(label: String) = await(label) {
                var button = find(label)
                while (button != null && !button.isClickable) button = button.parent
                button?.performAction(AccessibilityNodeInfo.ACTION_CLICK) == true
            }
            click("立即开启")
            await("subscription") { ui { screen.hasWindowFocus() && client()?.syncingClipboard == true } }
            val link = ui { checkNotNull(client()?.directTransport()) }
            check(store.syncClipboard(device.clientId))
            fun settings() = ui {
                MainActivity::class.java.getDeclaredMethod("showAppSettings").apply { isAccessible = true }.invoke(screen)
            }
            if (kernelSu) {
                settings()
                click("KernelSU 后台同步")
                await("KernelSU authorization result") {
                    rootStatus = ui { checkNotNull(client()).rootClipboardStatus }
                    rootStatus == RootClipboardStatus.ACTIVE || rootStatus == RootClipboardStatus.UNAVAILABLE
                }
                check(store.rootClipboard(device.clientId) && ui { client()?.syncingClipboard == true })
                test.sendKeyDownUpSync(android.view.KeyEvent.KEYCODE_BACK)
                await("return from settings") { ui { screen.hasWindowFocus() } }
            }
            ui {
                old = manager.primaryClip
                check(old == null || old!!.itemCount == 1 && old!!.getItemAt(0).text != null && old!!.getItemAt(0).uri == null)
                changed = true
            }
            if (kernelSu) {
                ui {
                    val clip = ClipData.newPlainText("QA", "sensitive-测试")
                    clip.description.extras = android.os.PersistableBundle().apply {
                        putBoolean("android.content.extra.IS_SENSITIVE", true)
                    }
                    manager.setPrimaryClip(clip)
                }
                SystemClock.sleep(500)
            }
            ui {
                manager.setPrimaryClip(ClipData.newPlainText("QA", "mobile-测试"))
            }
            SystemClock.sleep(500)
            ui { check(screen.moveTaskToBack(true)) }
            await("background service") { ui { TaskMonitor.holding(client()) && !screen.hasWindowFocus() } }
            if (kernelSu) {
                SystemClock.sleep(750)
                ui { manager.setPrimaryClip(ClipData.newPlainText("QA", "background-测试")) }
            }
            SystemClock.sleep(5000)
            check(ui { client()?.directTransport() === link && TaskMonitor.holding(client()) })
            context.startActivity(intent)
            await("same link in foreground") { ui { screen.hasWindowFocus() && client()?.directTransport() === link } }
            check(ui { manager.primaryClip?.getItemAt(0)?.text?.toString() == "desktop-测试" }) { "Missing background clipboard update" }
            settings()
            await("settings toggle") { find("同步剪贴板") != null }
            click("同步剪贴板")
            await("unsubscribe") { ui { !store.syncClipboard(device.clientId) && client()?.syncingClipboard == false } }
            check(!store.rootClipboard(device.clientId) && ui { client()?.rootClipboardStatus == RootClipboardStatus.OFF })
            test.sendKeyDownUpSync(android.view.KeyEvent.KEYCODE_BACK)
            await("no repeat prompt") { ui { screen.hasWindowFocus() } }
            check(find("现已支持同步剪贴板功能") == null)
            var accepted = false
            fun prompt() = ui {
                FeaturePrompt(screen).showOnce(screen, "qa", "测试", "QA") { accepted = true }
            }
            prompt()
            click("不感兴趣")
            await("dismissed") { ui { screen.hasWindowFocus() } }
            prompt()
            test.waitForIdleSync()
            check(!accepted && find("现已支持测试功能") == null)
            ui {
                if (changed) old?.let(manager::setPrimaryClip) ?: manager.clearPrimaryClip()
                changed = false
                check(screen.moveTaskToBack(true))
            }
            await("disconnect with switch off") { ui { client() == null } }
            return "LAN clipboard: opt-in, round trip, same background P2P, settings off and one-time prompt passed. KernelSU=$rootStatus"
        } finally {
            ui {
                client()?.syncClipboard(false)
                if (changed) old?.let(manager::setPrimaryClip) ?: manager.clearPrimaryClip()
                screen.finish()
            }
        }
    }
}
