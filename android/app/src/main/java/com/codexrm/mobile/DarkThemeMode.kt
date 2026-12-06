package com.codexrm.mobile

internal enum class DarkThemeMode(val key: String, val label: String) {
    ON("on", "开启"),
    OFF("off", "关闭"),
    SYSTEM("system", "跟随系统");

    fun isDark(systemDark: Boolean): Boolean = when (this) {
        ON -> true
        OFF -> false
        SYSTEM -> systemDark
    }

    companion object {
        fun fromPreference(key: String?, legacy: Boolean?): DarkThemeMode =
            entries.firstOrNull { it.key == key } ?: when (legacy) {
                true -> ON
                false -> OFF
                null -> SYSTEM
            }
    }
}
