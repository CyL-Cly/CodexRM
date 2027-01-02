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
// The installer registers the binary directory so that even launching the EXE
// directly uses the correct profile. Portable and primary builds keep their path.
inline wstring installationSuffix(const wstring& bin) {
    wchar_t id[81]{};
    DWORD bytes = sizeof id;
    auto status = RegGetValueW(HKEY_CURRENT_USER, L"Software\\CodexRM.Desktop.Installations",
                               bin.c_str(), RRF_RT_REG_SZ, nullptr, id, &bytes);
    if (status == ERROR_FILE_NOT_FOUND || status == ERROR_PATH_NOT_FOUND) return {};
    if (status != ERROR_SUCCESS || !*id || id[wcslen(id) - 1] == L'.' ||
        wcsspn(id, L"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-") != wcslen(id))
        throw std::runtime_error("Invalid desktop installation identity");
    if (!_wcsicmp(id, L"CodexRM.Desktop")) return {};
    return wstring(L".") + id;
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
    return path.get() + L"\\CodexRM-Client" + installationSuffix(binaryDir());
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

constexpr size_t maxPairLinkBytes = 8192;
inline bool validPairLink(std::string_view value) {
    constexpr std::string_view scheme = "codexrm://";
    if (value.size() <= scheme.size() || value.size() > maxPairLinkBytes ||
        _strnicmp(value.data(), scheme.data(), scheme.size()) != 0) return false;
    for (unsigned char ch : value)
        if (ch <= 0x20 || ch == 0x7f || ch == '"' || ch == '\\') return false;
    return MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, value.data(), int(value.size()), nullptr, 0) > 0;
}

struct Options {
    wstring backend, webDir, userData, config, report, url;
    string pairLink;
    bool mock = false, devtools = false, noTray = false, hidden = false, multi = false, version = false;

    void setPairLink(std::wstring_view value) {
        if (value.size() > maxPairLinkBytes) return;
        auto link = utf8(value);
        if (validPairLink(link)) pairLink = std::move(link);
    }
    void parse(int argc, LPWSTR* argv) {
        for (int i = 1; i < argc; ++i) {
            wstring flag = argv[i];
            if (flag.find(L':') != flag.npos) { setPairLink(flag); continue; }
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
                else if (flag == L"--pair-link") setPairLink(argv[i]);
                else throw std::invalid_argument("Unknown option");
            }
        }
    }
    bool persist() const { return url.empty() && report.empty(); }
    wstring clientDataDir() const {
        if (!userData.empty()) return userData;
        if (!config.empty()) return parent(config);
        return dataDir();
    }
    wstring profileDir() const {
        return userData.empty() ? clientDataDir() + L"\\WebView2" : userData;
    }
    wstring stateDir() const {
        if (!config.empty()) return parent(config);
        return clientDataDir() + L"\\.state";
    }
};

// WebView2 supplies canonical absolute source URLs. Reject ambiguous authorities
// and compare the complete scheme + host + effective port, never a URL prefix.
inline wstring httpOrigin(const wstring& url) {
    size_t start = url.find(L"://");
    if (start == wstring::npos || url.find_first_of(L"\\\r\n\t") != wstring::npos ||
        url.find(L'\0') != wstring::npos) return {};
    start += 3;
    wstring origin = url.substr(0, url.find_first_of(L"/?#", start));
    if (origin.size() <= start || origin.find_first_of(L" @%\"") != wstring::npos) return {};
    CharLowerBuffW(origin.data(), DWORD(origin.size()));
    bool https = origin.rfind(L"https://", 0) == 0;
    if (!https && origin.rfind(L"http://", 0) != 0) return {};
    auto port = origin.find(L':', origin[start] == L'[' ? origin.find(L']', start) : start);
    if (port == start) return {};
    if (port != origin.npos && origin.substr(port) == (https ? L":443" : L":80")) origin.resize(port);
    return origin;
}
inline bool loopbackOrigin(const wstring& origin) {
    if (origin.empty()) return false;
    auto host = origin.substr(origin.find(L"://") + 3);
    if (host.empty()) return false;
    auto port = host.find(L':', host.front() == L'[' ? host.find(L']') : 0);
    if (port != host.npos) {
        auto number = host.substr(port + 1);
        if (number.empty() || number.size() > 5 || number.front() == L'0' ||
            number.find_first_not_of(L"0123456789") != number.npos || std::stoul(number) > 65535) return false;
        host.resize(port);
    }
    return host == L"127.0.0.1" || host == L"[::1]" || host == L"localhost";
}
struct Destination {
    wstring url, origin;
    void set(wstring value) {
        url = std::move(value);
        origin = httpOrigin(url);
        if (!loopbackOrigin(origin) || !allows(url))
            throw std::invalid_argument("Expected the loopback desktop app shell");
    }
    // Compare raw paths. Never decode a route, accept a prefix, or grant the
    // native bridge to a transfer, preview or other API response on this origin.
    std::wstring_view path(const wstring& candidate) const {
        if (origin.empty() || httpOrigin(candidate) != origin) return {};
        auto start = candidate.find_first_of(L"/?#", candidate.find(L"://") + 3);
        if (start == candidate.npos || candidate[start] != L'/') return L"/";
        return std::wstring_view(candidate).substr(start, candidate.find_first_of(L"?#", start) - start);
    }
    bool allows(const wstring& candidate) const {
        auto p = path(candidate);
        return p == L"/" || p == L"/index.html";
    }
    bool allowsFrame(const wstring& candidate) const {
        return candidate == L"about:srcdoc" || candidate == L"about:blank" ||
               path(candidate) == L"/api/client/visualization/frame";
    }
};
