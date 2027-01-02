#pragma once
#include "native_util.h"
#include "wv2_compat.h"
#include <shobjidl.h>
#include <shellapi.h>
#include <strsafe.h>

namespace shell {
inline Json pick(HWND owner, const Json& payload, bool folder) {
    ComPtr<IFileOpenDialog> dialog;
    if (FAILED(CoCreateInstance(CLSID_FileOpenDialog, nullptr, CLSCTX_INPROC_SERVER,
                                IID_IFileOpenDialog, reinterpret_cast<void**>(dialog.GetAddressOf()))))
        throw std::runtime_error("Cannot create file dialog");
    FILEOPENDIALOGOPTIONS flags{};
    dialog->GetOptions(&flags);
    flags |= FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST | FOS_NOCHANGEDIR;
    if (folder) flags |= FOS_PICKFOLDERS;
    else {
        flags |= FOS_FILEMUSTEXIST;
        if (payload["multiple"].boolean(true)) flags |= FOS_ALLOWMULTISELECT;
    }
    if (FAILED(dialog->SetOptions(flags))) throw std::runtime_error("Invalid file dialog options");
    auto title = wide(payload["title"].str());
    if (!title.empty()) dialog->SetTitle(title.c_str());
    auto initial = wide(payload["defaultPath"].str());
    if (!initial.empty()) {
        ComPtr<IShellItem> item;
        if (SUCCEEDED(SHCreateItemFromParsingName(initial.c_str(), nullptr, IID_IShellItem,
                                                  reinterpret_cast<void**>(item.GetAddressOf()))))
            dialog->SetFolder(item.Get());
    }
    Json::Array paths;
    HRESULT result = dialog->Show(owner);
    if (SUCCEEDED(result)) {
        ComPtr<IShellItemArray> items;
        DWORD count = 0;
        if (FAILED(dialog->GetResults(items.GetAddressOf())) || FAILED(items->GetCount(&count)))
            throw std::runtime_error("Cannot read selection");
        for (DWORD i = 0; i < count; ++i) {
            ComPtr<IShellItem> item;
            TaskString path;
            if (SUCCEEDED(items->GetItemAt(i, item.GetAddressOf())) &&
                SUCCEEDED(item->GetDisplayName(SIGDN_FILESYSPATH, &path.p)))
                paths.emplace_back(utf8(path.get()));
        }
    } else if (result != HRESULT_FROM_WIN32(ERROR_CANCELLED)) throw std::runtime_error("File dialog failed");
    if (folder) return Obj{{"path", paths.empty() ? Json{} : paths.front()}};
    return Obj{{"paths", std::move(paths)}};
}

inline Json pickSave(HWND owner, const Json& payload) {
    ComPtr<IFileSaveDialog> dialog;
    if (FAILED(CoCreateInstance(CLSID_FileSaveDialog, nullptr, CLSCTX_INPROC_SERVER,
                                IID_IFileSaveDialog, reinterpret_cast<void**>(dialog.GetAddressOf()))))
        throw std::runtime_error("Cannot create save file dialog");
    FILEOPENDIALOGOPTIONS flags{};
    dialog->GetOptions(&flags);
    flags |= FOS_FORCEFILESYSTEM | FOS_PATHMUSTEXIST | FOS_NOCHANGEDIR | FOS_OVERWRITEPROMPT;
    if (FAILED(dialog->SetOptions(flags))) throw std::runtime_error("Invalid save dialog options");
    auto title = wide(payload["title"].str());
    if (!title.empty()) dialog->SetTitle(title.c_str());
    auto defName = wide(payload["defaultName"].str());
    if (defName.empty()) defName = L"download.bin";
    dialog->SetFileName(defName.c_str());
    auto initial = wide(payload["defaultPath"].str());
    if (!initial.empty()) {
        ComPtr<IShellItem> item;
        if (SUCCEEDED(SHCreateItemFromParsingName(initial.c_str(), nullptr, IID_IShellItem,
                                                  reinterpret_cast<void**>(item.GetAddressOf()))))
            dialog->SetFolder(item.Get());
    }
    Json pathValue;
    HRESULT result = dialog->Show(owner);
    if (SUCCEEDED(result)) {
        ComPtr<IShellItem> item;
        TaskString path;
        if (FAILED(dialog->GetResult(item.GetAddressOf())) ||
            FAILED(item->GetDisplayName(SIGDN_FILESYSPATH, &path.p)))
            throw std::runtime_error("Cannot read save path");
        pathValue = utf8(path.get());
    } else if (result != HRESULT_FROM_WIN32(ERROR_CANCELLED)) {
        throw std::runtime_error("Save file dialog failed");
    }
    return Obj{{"path", std::move(pathValue)}};
}

inline bool open(HWND owner, const wstring& value) {
    SHELLEXECUTEINFOW info{};
    info.cbSize = sizeof info;
    info.hwnd = owner;
    info.fMask = SEE_MASK_FLAG_NO_UI | SEE_MASK_NOASYNC;
    info.lpVerb = L"open";
    info.lpFile = value.c_str();
    info.nShow = SW_SHOWNORMAL;
    return ShellExecuteExW(&info);
}
inline bool external(HWND owner, const wstring& value) {
    if (value.empty() || value.find_first_of(L"\r\n\t\"\\") != wstring::npos) return false;
    if (httpOrigin(value).empty() && _wcsnicmp(value.c_str(), L"mailto:", 7)) return false;
    return open(owner, value);
}
inline bool path(HWND owner, const wstring& value, bool reveal) {
    // Never interpret a URL, shell namespace, or command line as a file path.
    if (value.size() < 3 || !iswalpha(value[0]) || value[1] != L':' ||
        (value[2] != L'\\' && value[2] != L'/') || value.find(L':', 2) != wstring::npos) return false;
    auto file = absolute(value);
    if (GetFileAttributesW(file.c_str()) == INVALID_FILE_ATTRIBUTES) return false;
    if (!reveal) return open(owner, file);
    PIDLIST_ABSOLUTE pidl = ILCreateFromPathW(file.c_str());
    if (!pidl) return false;
    HRESULT result = SHOpenFolderAndSelectItems(pidl, 0, nullptr, 0);
    ILFree(pidl);
    return SUCCEEDED(result);
}

inline wstring trayTooltip(const Json& p) {
    const auto status = p["status"].str();
    if (status != "idle" && status != "running" && status != "attention")
        throw std::invalid_argument("Invalid tray status");
    auto tip = wide(p["tooltip"].str());
    if (tip.empty()) tip = L"CodexRM";
    // Older pages supply the product name for every state.
    if (tip == L"CodexRM" || tip == L"CodexRM Desktop") {
        if (status == "attention") tip += L" · 需要处理";
        if (status == "running") tip += L" · 运行中";
    }
    return tip;
}

class Tray {
    NOTIFYICONDATAW data_{};
    bool active_ = false;
    wstring tip_ = L"CodexRM";
    string thread_;
    string device_;
public:
    static constexpr UINT message = WM_APP + 1;
    static constexpr UINT show = 1, newThread = 2, transfers = 3, settings = 4, quit = 5;
    bool active() const { return active_; }
    bool add(HWND hwnd, HICON icon) {
        data_.cbSize = sizeof data_;
        data_.hWnd = hwnd;
        data_.uID = 1;
        data_.uCallbackMessage = message;
        data_.hIcon = icon;
        data_.uFlags = NIF_ICON | NIF_MESSAGE | NIF_TIP;
        StringCchCopyW(data_.szTip, ARRAYSIZE(data_.szTip), tip_.c_str());
        active_ = Shell_NotifyIconW(NIM_ADD, &data_);
        return active_;
    }
    void remove() {
        if (active_) Shell_NotifyIconW(NIM_DELETE, &data_);
        active_ = false;
        thread_.clear();
        device_.clear();
    }
    void update(const Json& p) {
        tip_ = trayTooltip(p);
        data_.uFlags = NIF_TIP;
        StringCchCopyW(data_.szTip, ARRAYSIZE(data_.szTip), tip_.c_str());
        if (active_) Shell_NotifyIconW(NIM_MODIFY, &data_);
    }
    bool notify(const Json& p) {
        if (!active_) return false;
        data_.uFlags = NIF_INFO;
        data_.dwInfoFlags = NIIF_INFO;
        StringCchCopyW(data_.szInfoTitle, ARRAYSIZE(data_.szInfoTitle), wide(p["title"].str()).c_str());
        StringCchCopyW(data_.szInfo, ARRAYSIZE(data_.szInfo), wide(p["body"].str()).c_str());
        if (!Shell_NotifyIconW(NIM_MODIFY, &data_)) return false;
        thread_ = p["threadId"].str();
        device_ = p["deviceId"].str();
        return true;
    }
    string takeThread() { return std::exchange(thread_, {}); }
    string takeDevice() { return std::exchange(device_, {}); }
    UINT menu() const {
        HMENU menu = CreatePopupMenu();
        if (!menu) return 0;
        AppendMenuW(menu, MF_STRING, show, L"打开 CodexRM");
        AppendMenuW(menu, MF_STRING, newThread, L"新建对话");
        AppendMenuW(menu, MF_STRING, transfers, L"文件传输助手");
        AppendMenuW(menu, MF_STRING, settings, L"设置");
        AppendMenuW(menu, MF_SEPARATOR, 0, nullptr);
        AppendMenuW(menu, MF_STRING, quit, L"退出");
        SetMenuDefaultItem(menu, show, FALSE);
        POINT pt{};
        GetCursorPos(&pt);
        SetForegroundWindow(data_.hWnd);
        UINT cmd = TrackPopupMenu(menu, TPM_RETURNCMD | TPM_RIGHTBUTTON | TPM_NONOTIFY,
                                  pt.x, pt.y, 0, data_.hWnd, nullptr);
        DestroyMenu(menu);
        PostMessageW(data_.hWnd, WM_NULL, 0, 0);
        return cmd;
    }
};
} // namespace shell
