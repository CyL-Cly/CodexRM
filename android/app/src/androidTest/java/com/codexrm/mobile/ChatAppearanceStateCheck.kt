package com.codexrm.mobile

import android.app.Instrumentation
import android.content.Context
import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.res.Configuration
import android.graphics.drawable.ColorDrawable
import android.os.ParcelFileDescriptor
import android.os.SystemClock
import android.view.View
import android.view.accessibility.AccessibilityNodeInfo
import android.widget.EditText
import java.util.concurrent.atomic.AtomicReference

/** Isolated emulator QA: use real rotation, system night-mode events and settings interactions. */
internal object ChatAppearanceStateCheck {
    fun run(test: Instrumentation): String {
        val context = test.targetContext
        check(context.packageName.endsWith(".p2pqa"))
        fun shell(command: String): String = ParcelFileDescriptor.AutoCloseInputStream(
            test.uiAutomation.executeShellCommand(command),
        ).bufferedReader().use { it.readText().trim() }
        val originalNight = shell("cmd uimode night").substringAfterLast(' ')
        check(originalNight == "no" || originalNight == "yes") { "Use an emulator with explicit system theme" }
        val store = DeviceStore(context)
        val prefs = context.getSharedPreferences("ui_state", Context.MODE_PRIVATE)
        prefs.edit().remove("dark_theme_mode").remove("dark_theme").commit()
        check(store.darkThemeMode == DarkThemeMode.SYSTEM)
        prefs.edit().putBoolean("dark_theme", false).commit()
        check(store.darkThemeMode == DarkThemeMode.OFF)
        prefs.edit().putBoolean("dark_theme", true).commit()
        check(store.darkThemeMode == DarkThemeMode.ON)
        store.darkThemeMode = DarkThemeMode.SYSTEM
        store.legacySystemWarningShown = true
        store.save(listOf(Device("cli_00000000-0000-4000-8000-000000000001", "appearance-qa", "http://127.0.0.1:1",
            "appearance-qa", "Appearance QA", secureKey = android.util.Base64.encodeToString(ByteArray(32), android.util.Base64.NO_WRAP))))
        store.selectedId = "appearance-qa"
        var activity: MainActivity? = null
        fun <T> ui(block: () -> T): T {
            val result = AtomicReference<Result<T>>()
            test.runOnMainSync { result.set(runCatching(block)) }
            return result.get().getOrThrow()
        }
        fun waitFor(description: String, ready: () -> Boolean) {
            val deadline = SystemClock.uptimeMillis() + 6_000L
            do {
                if (ready()) return
                SystemClock.sleep(30)
            } while (SystemClock.uptimeMillis() < deadline)
            error("Timed out: $description")
        }
        fun find(label: String): AccessibilityNodeInfo? {
            val nodes = ArrayDeque<AccessibilityNodeInfo>()
            test.uiAutomation.rootInActiveWindow?.let(nodes::addLast)
            while (nodes.isNotEmpty()) {
                val node = nodes.removeFirst()
                if (node.text?.toString() == label || node.contentDescription?.toString() == label) return node
                for (i in 0 until node.childCount) node.getChild(i)?.let(nodes::addLast)
            }
            return null
        }
        fun click(label: String) = waitFor("click $label") {
            var target = find(label)
            while (target != null && !target.isClickable) target = target.parent
            target?.performAction(AccessibilityNodeInfo.ACTION_CLICK) == true
        }
        try {
            shell("cmd uimode night no")
            val screen = test.startActivitySync(Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) as MainActivity
            activity = screen
            fun field(name: String) = screen.javaClass.getDeclaredField(name).apply { isAccessible = true }
            fun list() = field("messageList").get(screen) as ChatListView
            fun composer() = field("composer").get(screen) as EditText
            fun settings() = field("settingsPage").get(screen) as SettingsPage
            fun orientation(request: Int, expected: Int) {
                ui { screen.requestedOrientation = request }
                waitFor("rotation to $expected") { ui {
                    screen.resources.configuration.orientation == expected &&
                        (list().width > list().height) == (expected == Configuration.ORIENTATION_LANDSCAPE) &&
                        list().width > 0 && list().childCount > 0
                } }
            }
            val adapter = ui {
                val adapter = list().adapter as MessageAdapter
                adapter.replace(listOf(ChatMessage("wide-reply", MessageKind.ASSISTANT, "Codex",
                    "The same reply should use the wider window immediately after rotation. ".repeat(95))))
                screen.javaClass.getDeclaredMethod("updateControls").apply { isAccessible = true }.invoke(screen)
                composer().setText("draft survives rotation and theme")
                check(!Ui.dark)
                adapter
            }
            fun body() = list().getChildAt(0)?.let(adapter::messageBody)
            orientation(ActivityInfo.SCREEN_ORIENTATION_PORTRAIT, Configuration.ORIENTATION_PORTRAIT)
            waitFor("portrait reply") { ui { list().childCount > 0 && list().getChildAt(0).width > 0 } }
            val portraitWidth = ui { checkNotNull(body()).width }
            orientation(ActivityInfo.SCREEN_ORIENTATION_LANDSCAPE, Configuration.ORIENTATION_LANDSCAPE)
            ui {
                val width = checkNotNull(body()).width
                check(width > portraitWidth && width >= (list().width - list().paddingLeft - list().paddingRight) * 9 / 10) {
                    "Rotated reply still narrow: $width (portrait=$portraitWidth, list=${list().width})"
                }
                check((field("composerZone").get(screen) as View).visibility == View.GONE)
                check(list().adapter === adapter)
                check(list().readingPosition() == ChatListView.ReadingPosition(null))
            }
            orientation(ActivityInfo.SCREEN_ORIENTATION_PORTRAIT, Configuration.ORIENTATION_PORTRAIT)
            ui {
                check(kotlin.math.abs(checkNotNull(body()).width - portraitWidth) <= 2)
                screen.javaClass.getDeclaredMethod("showAppSettings", Boolean::class.javaPrimitiveType)
                    .apply { isAccessible = true }.invoke(screen, false)
            }
            val settingsPage = ui { settings() }
            val settingsRoot = SettingsPage::class.java.getDeclaredField("settingsRoot").apply { isAccessible = true }
            fun selected(mode: DarkThemeMode) = waitFor("show selected theme ${mode.key}") {
                store.darkThemeMode == mode && find(mode.label) != null
            }
            fun expectTheme(dark: Boolean, systemDark: Boolean) = waitFor("app dark=$dark, system dark=$systemDark") {
                ui {
                    val config = screen.resources.configuration.uiMode and Configuration.UI_MODE_NIGHT_MASK
                    val expectedConfig = if (systemDark) Configuration.UI_MODE_NIGHT_YES else Configuration.UI_MODE_NIGHT_NO
                    val settingsBackground = (settingsRoot.get(settingsPage) as? View)?.background as? ColorDrawable
                    Ui.dark == dark && config == expectedConfig && body()?.currentTextColor == Ui.TEXT &&
                        settingsBackground?.color == Ui.BACKGROUND && settingsPage.isShowing && settings() === settingsPage &&
                        list().adapter === adapter && composer().text.toString() == "draft survives rotation and theme"
                }
            }
            fun select(mode: DarkThemeMode) {
                click("深色模式")
                click(mode.label)
                selected(mode)
            }
            selected(DarkThemeMode.SYSTEM)
            shell("cmd uimode night yes")
            expectTheme(dark = true, systemDark = true)
            select(DarkThemeMode.OFF)
            expectTheme(dark = false, systemDark = true)
            val lightList = ui { list() }
            shell("cmd uimode night no")
            expectTheme(dark = false, systemDark = false)
            check(ui { list() === lightList })
            select(DarkThemeMode.ON)
            expectTheme(dark = true, systemDark = false)
            select(DarkThemeMode.SYSTEM)
            expectTheme(dark = false, systemDark = false)
            shell("cmd uimode night yes")
            expectTheme(dark = true, systemDark = true)
            shell("cmd uimode night no")
            expectTheme(dark = false, systemDark = false)
            check(!prefs.contains("dark_theme"))
            return "PASS chat appearance: rotation reflow, three theme choices, migration, live system theme, transcript and draft preserved"
        } finally {
            ui { activity?.finish() }
            shell("cmd uimode night $originalNight")
        }
    }
}
