package com.codexrm.mobile

import android.content.Context

/** The stable id is independent of app version, translation and paired device. */
internal class FeaturePrompt(context: Context) {
    private val shown = context.getSharedPreferences("feature_prompts", Context.MODE_PRIVATE)

    fun markSeen(id: String) = shown.edit().putBoolean(id, true).apply()

    fun showOnce(activity: MainActivity, id: String, name: String, description: String, enable: () -> Unit) {
        if (shown.getBoolean(id, false)) return
        MiuixDialog.Builder(activity)
            .setTitle("现已支持${name}功能")
            .setMessage(description)
            .setNegativeButton("不感兴趣", null)
            .setPositiveButton("立即开启") { _, _ -> enable() }
            .show()
        markSeen(id)
    }
}
