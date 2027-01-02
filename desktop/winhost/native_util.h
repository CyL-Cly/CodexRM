#pragma once
#include "json_mini.h"
#include <windows.h>
#include <shlobj.h>
#include <shlwapi.h>
#include <algorithm>
#include <memory>

using std::string;
using std::wstring;
using Obj = Json::Object;

struct Handle {
    HANDLE h = nullptr;
    Handle() = default;
    explicit Handle(HANDLE value) : h(value) {}
    Handle(const Handle&) = delete;
    Handle& operator=(const Handle&) = delete;
    ~Handle() { reset(); }
    explicit operator bool() const { return h && h != INVALID_HANDLE_VALUE; }
    void reset(HANDLE value = nullptr) {
        if (*this) CloseHandle(h);
        h = value;
    }
};
struct TaskString {
    LPWSTR p = nullptr;
    TaskString() = default;
    TaskString(const TaskString&) = delete;
    ~TaskString() { CoTaskMemFree(p); }
    wstring get() const { return p ? p : L""; }
};

inline wstring wide(std::string_view s) {
    if (s.empty()) return {};
    int n = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s.data(), int(s.size()), nullptr, 0);
    if (!n || s.find('\0') != s.npos) throw std::invalid_argument("Invalid text");
    wstring out(n, 0);
    MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, s.data(), int(s.size()), out.data(), n);
    return out;
}
inline string utf8(std::wstring_view s) {
    if (s.empty()) return {};
    int n = WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, s.data(), int(s.size()), nullptr, 0, nullptr, nullptr);
    if (!n) throw std::invalid_argument("Invalid text");
    string out(n, 0);
    WideCharToMultiByte(CP_UTF8, WC_ERR_INVALID_CHARS, s.data(), int(s.size()), out.data(), n, nullptr, nullptr);
    return out;
}
inline wstring absolute(const wstring& path) {
    DWORD n = GetFullPathNameW(path.c_str(), 0, nullptr, nullptr);
    wstring result(n, 0);
    if (!n || GetFullPathNameW(path.c_str(), n, result.data(), nullptr) != n - 1)
        throw std::invalid_argument("Invalid path");
    result.resize(n - 1);
    return result;
}
inline wstring parent(const wstring& path) {
    return path.substr(0, path.find_last_of(L"\\/"));
}
inline wstring binaryDir() {
    wstring path(32768, 0);
    DWORD n = GetModuleFileNameW(nullptr, path.data(), DWORD(path.size()));
    if (!n || n >= path.size()) throw std::runtime_error("Cannot locate CodexRM.exe");
    path.resize(n);
    return parent(path);
}
inline wstring dataDir() {
    DWORD n = GetEnvironmentVariableW(L"CODEXRM_CLIENT_DATA_DIR", nullptr, 0);
    if (n > 1) {
        wstring v(n, 0);
        DWORD r = GetEnvironmentVariableW(L"CODEXRM_CLIENT_DATA_DIR", v.data(), n);
        if (r && r < n) {
            v.resize(r);
            return absolute(v);
        }
    }
    TaskString path;
    if (FAILED(SHGetKnownFolderPath(FOLDERID_LocalAppData, 0, nullptr, &path.p)))
        throw std::runtime_error("Cannot locate LocalAppData");
    return path.get() + L"\\CodexRM-Client";
}
inline bool ensureDir(const wstring& path) {
    int result = SHCreateDirectoryExW(nullptr, path.c_str(), nullptr);
    return result == ERROR_SUCCESS || result == ERROR_ALREADY_EXISTS;
}
inline bool saveJson(const wstring& path, const Json& json) {
    string content = json.dump() + "\n";
    if (!ensureDir(parent(path))) return false;
    wstring tmp = path + L"." + std::to_wstring(GetCurrentProcessId()) + L".tmp";
    Handle f(CreateFileW(tmp.c_str(), GENERIC_WRITE, 0, nullptr, CREATE_NEW, FILE_ATTRIBUTE_NORMAL, nullptr));
    if (!f) return false;
    DWORD bytes = 0;
    bool ok = WriteFile(f.h, content.data(), DWORD(content.size()), &bytes, nullptr) &&
              bytes == content.size() && FlushFileBuffers(f.h);
    f.reset();
    if (ok && MoveFileExW(tmp.c_str(), path.c_str(), MOVEFILE_REPLACE_EXISTING | MOVEFILE_WRITE_THROUGH))
        return true;
    DeleteFileW(tmp.c_str());
    return false;
}
inline Json readPlacement(const wstring& path) {
    Handle f(CreateFileW(path.c_str(), GENERIC_READ, FILE_SHARE_READ | FILE_SHARE_DELETE,
                         nullptr, OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, nullptr));
    char buffer[4096];
    DWORD n = 0;
    if (f && ReadFile(f.h, buffer, sizeof buffer, &n, nullptr) && n < sizeof buffer) {
        try { return Json::parse({buffer, n}); } catch (const std::invalid_argument&) {}
    }
    return {};
}

struct Options {
    wstring backend, webDir, userData, config, report, url, pairLink;
    bool mock = false, devtools = false, noTray = false, hidden = false, multi = false, version = false;

    void parse(int argc, LPWSTR* argv) {
        for (int i = 1; i < argc; ++i) {
            wstring flag = argv[i];
            if (flag.rfind(L"codexrm://", 0) == 0 || flag.rfind(L"CODEXRM://", 0) == 0) { pairLink = flag; continue; }
            if (flag == L"--mock") mock = true;
            else if (flag == L"--no-tray") noTray = true;
            else if (flag == L"--devtools") devtools = true;
            else if (flag == L"--hidden-start") hidden = true;
            else if (flag == L"--allow-multi") multi = true;
            else if (flag == L"--version") version = true;
            else {
                if (++i >= argc || !*argv[i]) throw std::invalid_argument("Missing option value");
                if (flag == L"--backend") backend = absolute(argv[i]);
                else if (flag == L"--web-dir") webDir = absolute(argv[i]);
                else if (flag == L"--user-data-dir") userData = absolute(argv[i]);
                else if (flag == L"--config") config = absolute(argv[i]);
                else if (flag == L"--smoke-test") report = absolute(argv[i]);
                else if (flag == L"--url") url = argv[i];
                else if (flag == L"--pair-link") pairLink = argv[i];
                else throw std::invalid_argument("Unknown option");
            }
        }
    }
    bool persist() const { return url.empty() && report.empty(); }
    wstring stateDir() const {
        if (!config.empty()) return parent(config);
        if (!report.empty() && !userData.empty()) return userData + L"\\.state";
        return dataDir() + L"\\.state";
    }
};

// WebView2 supplies canonical absolute source URLs. Reject ambiguous authorities
// and compare the complete scheme + host + effective port, never a URL prefix.
inline wstring httpOrigin(const wstring& url) {
    size_t start = url.find(L"://");
    if (start == wstring::npos || url.find_first_of(L"\\\r\n\t") != wstring::npos) return {};
    start += 3;
    wstring origin = url.substr(0, url.find_first_of(L"/?#", start));
    if (origin.size() <= start || origin.find_first_of(L" @%\"") != wstring::npos) return {};
    CharLowerBuffW(origin.data(), DWORD(origin.size()));
    bool https = origin.rfind(L"https://", 0) == 0;
    if (!https && origin.rfind(L"http://", 0) != 0) return {};
    auto port = origin.find_last_of(L':');
    if (port >= start && (origin.substr(port) == (https ? L":443" : L":80"))) origin.resize(port);
    return origin;
}
inline wstring filePath(const wstring& url) {
    if (_wcsnicmp(url.c_str(), L"file:///", 8)) return {};
    wstring path(32768, 0);
    DWORD n = DWORD(path.size());
    if (FAILED(PathCreateFromUrlW(url.substr(0, url.find_first_of(L"?#")).c_str(), path.data(), &n, 0)))
        return {};
    path.resize(n);
    return absolute(path);
}
struct Destination {
    wstring url, origin, file;
    void set(wstring value) {
        if (!PathIsURLW(value.c_str()) || (value.size() > 1 && value[1] == L':')) {
            url.resize(32768);
            DWORD n = DWORD(url.size());
            if (FAILED(UrlCreateFromPathW(absolute(value).c_str(), url.data(), &n, 0)))
                throw std::invalid_argument("Invalid local page");
            url.resize(n);
        } else url = std::move(value);
        origin = httpOrigin(url);
        file = filePath(url);
        if (origin.empty() && file.empty()) throw std::invalid_argument("Expected an HTTP(S) URL or local file");
    }
    bool allows(const wstring& candidate) const {
        if (!origin.empty()) return httpOrigin(candidate) == origin;
        return !file.empty() && filePath(candidate) == file;
    }
    bool allowsFrame(const wstring& candidate) const {
        return candidate == L"about:srcdoc" || candidate == L"about:blank" || allows(candidate) ||
               (!origin.empty() && candidate.rfind(L"blob:" + origin + L"/", 0) == 0);
    }
};
