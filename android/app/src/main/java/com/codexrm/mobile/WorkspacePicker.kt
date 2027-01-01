package com.codexrm.mobile

import android.content.Context
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalSoftwareKeyboardController
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.unit.dp
import org.json.JSONObject
import top.yukonga.miuix.kmp.basic.BasicComponent
import top.yukonga.miuix.kmp.basic.ButtonDefaults
import top.yukonga.miuix.kmp.basic.Text
import top.yukonga.miuix.kmp.basic.TextButton
import top.yukonga.miuix.kmp.basic.TextField
import top.yukonga.miuix.kmp.preference.ArrowPreference
import top.yukonga.miuix.kmp.preference.CheckboxPreference
import top.yukonga.miuix.kmp.theme.MiuixTheme

internal class WorkspacePicker(
    private val windows: Boolean,
    private val canBrowse: Boolean,
    private val rpc: (String, JSONObject, RpcCallback) -> Unit,
    private val active: () -> Boolean,
    private val onSelected: (String) -> Unit,
    private val onAdded: () -> Unit,
) {
    private val start = if (windows) "" else "/"
    private var version = 0
    private var closed = false
    private var reading by mutableStateOf(false)
    private var adding by mutableStateOf(false)
    private var hidden by mutableStateOf(false)
    private var input by mutableStateOf(TextFieldValue())
    private var path by mutableStateOf("")
    private var parent by mutableStateOf("")
    private var home by mutableStateOf("~")
    private var entries by mutableStateOf(emptyList<Workspace>())
    private var message by mutableStateOf("")
    private var recent by mutableStateOf(false)
    private val target: String get() = if (input.text == path) path else input.text.trim()

    fun show(context: Context, choosing: Boolean, paths: List<String>) {
        val title = if (choosing) "选择工作目录" else "添加工作区"
        val hint = if (canBrowse) null else "电脑未开放目录浏览，可直接输入完整路径。"
        val dialog = showMiuixSelectionDialog(context, title, hint) { close ->
            Contents(paths, if (choosing) "选择此目录" else "添加此文件夹", close)
        }
        dialog.setOnDismissListener { closed = true }
        if (canBrowse) browse(start)
    }

    private fun browse(target: String) {
        if (closed || adding || !canBrowse || !active()) return
        val request = ++version
        val drives = windows && target.isEmpty()
        // Older Agents ignore rootsOnly. Ask for home and use only their drive metadata.
        val params = JSONObject().put("path", if (drives) "~" else target).put("showHidden", hidden)
        if (drives) params.put("rootsOnly", true)
        reading = true
        message = ""
        rpc("codexrm/fs/list", params) { result, error ->
            if (closed || request != version || !active()) return@rpc
            reading = false
            if (result == null) {
                message = error?.message ?: "无法读取目录"
                return@rpc
            }
            path = if (drives) "" else result.string("path")
            input = TextFieldValue(path, TextRange(path.length))
            parent = if (drives) "" else result.string("parent")
            home = result.string("home").ifEmpty { "~" }
            val rows = result.arrayAt(if (drives) "roots" else "directories")
            entries = (0 until rows.length()).mapNotNull { rows.optJSONObject(it)?.let(Workspace::fromJson) }
            message = when {
                drives && entries.isEmpty() -> "没有可用盘符，可直接输入完整路径。"
                !drives && result.optBoolean("truncated") -> "仅显示前 500 个子目录，也可以输入完整路径。"
                entries.isEmpty() -> "此目录没有可显示的子文件夹。"
                else -> ""
            }
        }
    }

    private fun confirm(close: () -> Unit) {
        val selected = target
        if (closed || selected.isEmpty() || reading || adding || !active()) return
        adding = true
        rpc("codexrm/workspace/add", JSONObject().put("path", selected)) { result, error ->
            if (!active()) return@rpc
            adding = false
            if (result == null) {
                message = error?.message ?: "无法使用此目录"
            } else {
                if (!closed) {
                    onSelected(result.string("path").ifBlank { selected })
                    close()
                }
                onAdded()
            }
        }
    }

    @Composable
    private fun Contents(paths: List<String>, action: String, close: () -> Unit) {
        val keyboard = LocalSoftwareKeyboardController.current
        val showingDirectory = canBrowse && target == path
        fun navigate(destination: String) {
            keyboard?.hide()
            browse(destination)
        }
        Column {
            if (!recent) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                    TextField(
                        value = input,
                        onValueChange = {
                            if (input.text != it.text) {
                                version++
                                reading = false
                                message = ""
                            }
                            input = it
                        },
                        label = "输入电脑上的完整路径", useLabelAsPlaceholder = true,
                        enabled = !adding, singleLine = true, modifier = Modifier.weight(1f),
                        keyboardOptions = KeyboardOptions(
                            autoCorrectEnabled = false, imeAction = if (canBrowse) ImeAction.Go else ImeAction.Done,
                        ),
                        keyboardActions = KeyboardActions(
                            onGo = { navigate(target.ifEmpty { start }) },
                            onDone = { keyboard?.hide(); confirm(close) },
                        ),
                        textStyle = MiuixTheme.textStyles.main.copy(color = MiuixTheme.colorScheme.onSurface),
                    )
                    if (canBrowse) Shortcut("前往") { navigate(target.ifEmpty { start }) }
                }
            }
            Row(Modifier.horizontalScroll(rememberScrollState()).padding(vertical = 6.dp), horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                if (paths.isNotEmpty()) Shortcut(if (recent) "返回" else "最近目录") {
                    keyboard?.hide()
                    recent = !recent
                }
                if (!recent && canBrowse) {
                    if (showingDirectory && path.isNotEmpty() && path != start) Shortcut("上一级") { navigate(parent.ifEmpty { start }) }
                    Shortcut(if (windows) "此电脑" else "根目录") { navigate(start) }
                    Shortcut("主目录") { navigate(home) }
                }
            }
            if (!recent && (reading || message.isNotEmpty())) {
                Text(if (reading) "正在读取…" else message, color = MiuixTheme.colorScheme.onSurfaceSecondary)
            }
            key(path, recent) {
                LazyColumn(Modifier.weight(1f, fill = false).fillMaxWidth().heightIn(max = 350.dp)) {
                    if (recent) {
                        items(paths) { item ->
                            BasicComponent(title = item, onClick = {
                                if (active()) { onSelected(item); close() }
                            })
                        }
                    } else if (showingDirectory) {
                        items(entries) { entry ->
                            ArrowPreference(title = entry.name, onClick = { navigate(entry.path) })
                        }
                    }
                }
            }
            if (!recent && showingDirectory && path.isNotEmpty() && !adding) {
                CheckboxPreference(title = "显示隐藏目录", checked = hidden, onCheckedChange = {
                    hidden = it
                    browse(path)
                })
            }
            Row(Modifier.fillMaxWidth().padding(top = 8.dp), horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                val padding = PaddingValues(horizontal = 6.dp, vertical = 12.dp)
                TextButton("取消", close, Modifier.weight(1f), insideMargin = padding)
                if (!recent) TextButton(action, { confirm(close) }, Modifier.weight(1f),
                    enabled = !reading && !adding && target.isNotEmpty(),
                    colors = ButtonDefaults.textButtonColorsPrimary(), insideMargin = padding)
            }
        }
    }

    @Composable
    private fun Shortcut(label: String, click: () -> Unit) {
        TextButton(label, click, enabled = !adding, insideMargin = PaddingValues(horizontal = 12.dp, vertical = 10.dp))
    }
}
