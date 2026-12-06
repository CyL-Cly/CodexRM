package com.codexrm.mobile

import android.app.Activity
import android.content.Intent
import android.content.res.Configuration
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.ColorFilter
import android.graphics.PixelFormat
import android.graphics.RectF
import android.graphics.drawable.Drawable
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.view.View
import android.view.ViewGroup
import android.view.accessibility.AccessibilityNodeInfo
import android.widget.TextView
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

internal object ChatHeaderCheck {
    fun run(test: ImageRenderingInstrumentation) {
        var activity: MainActivity? = null
        try {
            val context = test.targetContext
            check(context.packageName.endsWith(".imageqa"))
            DeviceStore(context).apply {
                save(listOf(Device("cli_00000000-0000-4000-8000-000000000001", "header-qa", "http://127.0.0.1:1",
                    "header-qa", "顶栏验收设备", secureKey = android.util.Base64.encodeToString(ByteArray(32), android.util.Base64.NO_WRAP))))
                selectedId = "header-qa"
                darkThemeMode = DarkThemeMode.ON
                legacySystemWarningShown = true
            }
            val screen = test.startActivitySync(Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)) as MainActivity
            activity = screen
            fun <T> ui(block: () -> T): T {
                val result = AtomicReference<Result<T>>()
                test.runOnMainSync { result.set(runCatching(block)) }
                return result.get().getOrThrow()
            }
            fun field(name: String) = screen.javaClass.getDeclaredField(name).apply { isAccessible = true }
            fun call(name: String) = screen.javaClass.getDeclaredMethod(name).apply { isAccessible = true }.invoke(screen)
            fun header() = field("topbar").get(screen) as ViewGroup
            fun navigation() = header().getChildAt(0) as ViewGroup
            fun navigationIcon(button: ViewGroup = navigation()) = IconView::class.java.getDeclaredField("icon")
                .apply { isAccessible = true }.get(button.getChildAt(0)) as String
            fun checkSidebarButton() {
                check(navigationIcon() == "menu-minimal")
                check(navigation().performClick() && field("sidebarOpen").getBoolean(screen))
                screen.javaClass.getDeclaredMethod("closeSidebar", Boolean::class.javaPrimitiveType)
                    .apply { isAccessible = true }.invoke(screen, true)
            }
            fun label() = (field("topbarTitle").get(screen) as TextView).text.toString()
            fun settle() { test.waitForIdleSync(); SystemClock.sleep(250) }
            fun transferSurface() = field("transferSurface").get(screen) as ViewGroup
            fun transferNavigation() = (transferSurface().getChildAt(1) as ViewGroup).getChildAt(0) as ViewGroup
            fun previewTransferBack(fromRight: Boolean) {
                val surface = transferSurface()
                val chat = field("chatSurface").get(screen) as View
                val accessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS
                val previousX = chat.translationX
                val direction = if (fromRight) -1 else 1
                check(surface.width > 0 && !chat.isShown)
                screen.javaClass.getDeclaredMethod("startBackGesture", Float::class.javaPrimitiveType, Boolean::class.javaPrimitiveType)
                    .apply { isAccessible = true }.invoke(screen, 0f, fromRight)
                screen.javaClass.getDeclaredMethod("progressBackGesture", Float::class.javaPrimitiveType)
                    .apply { isAccessible = true }.invoke(screen, 0.4f)
                check(surface.translationX == direction * surface.width * 0.4f && surface.translationY == 0f)
                check(surface.scaleX == 1f && surface.scaleY == 1f && surface.alpha == 1f)
                check(surface.getChildAt(1).translationX == 0f) // Header moves with the same page layer.
                check(chat.isShown && chat.translationX == previousX && chat.importantForAccessibility == accessibility)
            }
            fun sidebarBar() = (field("sidebarHeader").get(screen) as ViewGroup).getChildAt(0) as ViewGroup
            fun verifySidebarLayout() {
                val drawer = field("sidebar").get(screen) as ViewGroup
                val bar = sidebarBar()
                check(drawer.background is ChatWallpaper && drawer.clipToOutline)
                check(bar.height == header().height && bar.childCount == 4)
                val pills = (0 until bar.childCount).map(bar::getChildAt)
                check(pills.all { it.width >= Ui.dp(screen, 48) && it.height == Ui.dp(screen, 48) })
                check(pills.zipWithNext().all { (a, b) -> a.right < b.left } && pills.last().right <= bar.width)
                check(pills.map { it.contentDescription } == listOf("关闭侧栏", "搜索对话", "文件传输助手", "新建会话"))
            }
            fun shot(name: String, fullHeight: Boolean = false) {
                settle()
                val full = checkNotNull(test.uiAutomation.takeScreenshot())
                val y = ui { IntArray(2).also(header()::getLocationOnScreen)[1] }
                val image = if (fullHeight) full else Bitmap.createBitmap(full, 0, y, full.width, Ui.dp(screen, 112))
                File(context.filesDir, "$name.png").outputStream().use { image.compress(Bitmap.CompressFormat.PNG, 100, it) }
                image.recycle()
                if (image !== full) full.recycle()
            }
            fun clickMenuEntry(title: String) {
                ui { check(header().getChildAt(2).performClick()) }
                settle()
                val queue = ArrayDeque<AccessibilityNodeInfo>()
                test.uiAutomation.rootInActiveWindow?.let(queue::addLast)
                while (queue.isNotEmpty()) {
                    val node = queue.removeFirst()
                    if (node.contentDescription?.startsWith("$title，") == true) {
                        val bounds = android.graphics.Rect().also(node::getBoundsInScreen)
                        val bottom = ui { IntArray(2).also(header()::getLocationOnScreen)[1] + header().height }
                        check(bounds.top >= bottom) { "Overflow should open below the header: $bounds, header ends at $bottom" }
                        check(node.performAction(AccessibilityNodeInfo.ACTION_CLICK))
                        settle()
                        return
                    }
                    for (i in 0 until node.childCount) node.getChild(i)?.let(queue::addLast)
                }
                error("Missing menu entry: $title")
            }

            settle()
            ui {
                check(label() == "CodexRM")
                val header = header()
                val left = header.getChildAt(0)
                val center = header.getChildAt(1)
                val right = header.getChildAt(2)
                check(header.childCount == 3 && left.width == left.height && right.width == right.height)
                check(left.right < center.left && center.right < right.left && right.right < header.width) {
                    "Header layout: left=${left.right}, center=${center.left}..${center.right}, right=${right.left}..${right.right}, total=${header.width}"
                }
                check(!center.isClickable)
                checkSidebarButton()
            }

            ui {
                val reply = (1..22).joinToString("\n\n") { "第 $it 行：滚动聊天时检验磨砂顶栏。" }
                val snapshot = JSONObject().put("id", "header-thread").put("name", "聊天顶栏")
                    .put("status", JSONObject().put("type", "idle"))
                    .put("turns", JSONArray().put(JSONObject().put("id", "turn").put("status", "completed")
                        .put("items", JSONArray().put(JSONObject().put("id", "reply").put("type", "agentMessage").put("text", reply)))))
                field("currentThreadId").set(screen, "header-thread")
                screen.javaClass.getDeclaredMethod("replaceLatestSnapshot", JSONObject::class.java, String::class.java)
                    .apply { isAccessible = true }.invoke(screen, snapshot, null)
                call("updateControls")
                check(label() == "聊天顶栏" && header().getChildAt(1).isClickable)
                checkSidebarButton()
            }
            shot("chat-header-dark")
            val appearance = ui { field("appearance").get(screen) as ChatAppearance }
            ui {
                appearance.reset(AppearanceArea.CHAT)
                appearance.reset(AppearanceArea.SIDEBAR)
                (field("threadList").get(screen) as ThreadListState).commit(listOf(
                    ThreadSummary("header-thread", "聊天顶栏", "/project", false, 6),
                    ThreadSummary("android-test", "Android 布局验收", "/project", true, 5),
                    ThreadSummary("file-test", "文件传输助手", "/project", false, 4),
                ))
                check(navigation().performClick())
            }
            settle()
            ui {
                verifySidebarLayout()
                val recent = field("recentTab").get(screen) as View
                val workspaces = field("workspacesTab").get(screen) as View
                val devices = field("sidebarDeviceButton").get(screen) as View
                check(recent.isSelected)
                check(workspaces.performClick() && workspaces.isSelected && !recent.isSelected)
                check(recent.performClick() && recent.isSelected)
                check(devices.performClick() && (field("deviceDropdown").get(screen) as View).isShown)
                check(devices.performClick() && !(field("deviceDropdown").get(screen) as View).isShown)
            }
            shot("sidebar-dark", fullHeight = true)
            val tile = Bitmap.createBitmap(40, 40, Bitmap.Config.ARGB_8888).apply { eraseColor(Color.MAGENTA) }
            fun saveWallpaper(area: AppearanceArea) {
                val complete = CountDownLatch(1)
                var saved = false
                ui {
                    appearance.saveCrop(area, tile, RectF(0f, 0f, 40f, 40f)) {
                        saved = it
                        complete.countDown()
                    }
                }
                check(complete.await(6, TimeUnit.SECONDS) && saved)
            }
            try {
                saveWallpaper(AppearanceArea.CHAT)
                ui { check((field("sidebar").get(screen) as View).background is WallpaperDrawable) }
                saveWallpaper(AppearanceArea.SIDEBAR)
                ui {
                    val drawer = field("sidebar").get(screen) as View
                    val override = drawer.background
                    appearance.reset(AppearanceArea.CHAT)
                    check(override is WallpaperDrawable && drawer.background === override)
                }
            } finally {
                ui { appearance.reset(AppearanceArea.SIDEBAR); appearance.reset(AppearanceArea.CHAT) }
                tile.recycle()
            }
            ui {
                verifySidebarLayout()
                check(sidebarBar().getChildAt(0).performClick() && !field("sidebarOpen").getBoolean(screen))
            }
            settle()
            val list = ui { field("messageList").get(screen) as ChatListView }
            ui {
                check(!list.clipToPadding && list.paddingTop > header().height)
                // Exercise the configuration handling without changing the connected device's rotation settings.
                val portrait = screen.resources.configuration
                val landscape = Configuration(portrait).apply {
                    orientation = Configuration.ORIENTATION_LANDSCAPE
                    smallestScreenWidthDp = 360
                }
                val readingMode = screen.javaClass.getDeclaredMethod("applyReadingMode", Configuration::class.java)
                    .apply { isAccessible = true }
                readingMode.invoke(screen, landscape)
                check(header().visibility == View.GONE && list.paddingTop == Ui.dp(screen, 8))
                readingMode.invoke(screen, Configuration(portrait).apply { orientation = Configuration.ORIENTATION_PORTRAIT })
                check(header().isShown && list.paddingTop > header().height)
                val diff = field("latestDiff")
                val banner = field("diffButton").get(screen) as View
                diff.set(screen, "diff --git a/file b/file")
                call("updateDiffButton")
                check(banner.visibility == View.VISIBLE && list.paddingTop == Ui.dp(screen, 8))
                diff.set(screen, "")
                call("updateDiffButton")
                check(banner.visibility == View.GONE && list.paddingTop > header().height)
            }
            clickMenuEntry("选择设备")
            ui {
                val popup = field("devicePopup").get(screen) as MiuixDialogHost
                check(popup.isShowing)
                popup.dismiss()
            }
            clickMenuEntry("文件传输助手")
            ui {
                check((field("transferPage").get(screen) as View).isShown)
                check(transferNavigation().contentDescription == "返回聊天")
                check(navigationIcon(transferNavigation()) == "back")
                val titles = arrayListOf<View>()
                transferSurface().findViewsWithText(titles, "文件传输助手", View.FIND_VIEWS_WITH_TEXT)
                check(titles.any { it is TextView && it.text == "文件传输助手" })
            }
            val page = ui { field("transferPage").get(screen) }
            val history = ui { field("currentThreadId").get(screen) }
            ui { previewTransferBack(fromRight = false) }
            shot("transfer-back-preview")
            ui { call("cancelSystemBack") }
            settle()
            ui {
                check(field("transferPage").get(screen) === page)
                check(transferSurface().translationX == 0f && transferSurface().isShown)
                check(!(field("chatSurface").get(screen) as View).isShown)
                previewTransferBack(fromRight = true)
                call("invokeSystemBack")
            }
            settle()
            ui {
                check(field("transferPage").get(screen) == null && field("currentThreadId").get(screen) == history)
                check(header().isShown && label() == "聊天顶栏")
                call("openTransfers")
                check(transferNavigation().performClick())
                check(label() == "聊天顶栏" && field("transferPage").get(screen) == null)
                check(navigationIcon() == "menu-minimal")
                screen.javaClass.getDeclaredMethod("setDarkThemeMode", DarkThemeMode::class.java)
                    .apply { isAccessible = true }.invoke(screen, DarkThemeMode.OFF)
            }
            shot("chat-header-light")
            ui { check(navigation().performClick()) }
            settle()
            ui { verifySidebarLayout() }
            shot("sidebar-light", fullHeight = true)
            ui { check(sidebarBar().getChildAt(0).performClick()) }
            settle()
            if (Build.VERSION.SDK_INT >= 31) {
                val boundary = ui {
                    (field("chatBody").get(screen) as View).visibility = View.INVISIBLE
                    val head = header()
                    val pill = head.getChildAt(1)
                    val origin = IntArray(2).also(head::getLocationOnScreen)
                    val x = pill.left + pill.width * 3 / 4
                    val y = origin[1] + pill.top + Ui.dp(screen, 10)
                    (head.parent.parent as View).background = object : Drawable() {
                        override fun draw(canvas: Canvas) {
                            val paint = android.graphics.Paint().apply { color = Color.RED }
                            canvas.drawRect(0f, 0f, x.toFloat(), bounds.height().toFloat(), paint)
                            paint.color = Color.BLUE
                            canvas.drawRect(x.toFloat(), 0f, bounds.width().toFloat(), bounds.height().toFloat(), paint)
                        }
                        override fun setAlpha(alpha: Int) = Unit
                        override fun setColorFilter(filter: ColorFilter?) = Unit
                        @Deprecated("Required by Drawable") override fun getOpacity() = PixelFormat.OPAQUE
                    }
                    (head.parent as View).invalidate()
                    (origin[0] + x) to y
                }
                settle()
                val image = checkNotNull(test.uiAutomation.takeScreenshot())
                try {
                    val (x, y) = boundary
                    val step = Ui.dp(screen, 13)
                    val left = Color.red(image.getPixel(x - step, y))
                    val mid = Color.red(image.getPixel(x, y))
                    val right = Color.red(image.getPixel(x + step, y))
                    check(left > mid + 3 && mid > right + 3) { "Expected an actual blurred transition, got $left, $mid, $right at ($x, $y), screenshot ${image.width}x${image.height}" }
                } finally {
                    image.recycle()
                    ui { (field("chatBody").get(screen) as View).visibility = View.VISIBLE }
                }
            }
            clickMenuEntry("新会话")
            ui { check(label() == "CodexRM" && field("currentThreadId").get(screen) == "") }
            test.finish(Activity.RESULT_OK, Bundle().apply { putString("stream", "\nChat header: capsule layout, themes, GPU blur (API 31+), sidebar styles and wallpaper, overflow, predictive transfer back and reading mode OK\n") })
        } catch (error: Throwable) {
            test.finish(Activity.RESULT_CANCELED, Bundle().apply { putString("stream", "\n${error.stackTraceToString()}\n") })
        } finally { activity?.let { test.runOnMainSync { it.finish() } } }
    }
}
