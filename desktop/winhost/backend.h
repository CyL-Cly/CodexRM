#pragma once
#include "native_util.h"

// Quote argv values for CommandLineToArgvW, including trailing backslashes.
inline wstring quoteArg(const wstring& value) {
    wstring out = L"\"";
    size_t slashes = 0;
    for (wchar_t ch : value) {
        if (ch == L'\\') { ++slashes; continue; }
        out.append(ch == L'"' ? slashes * 2 + 1 : slashes, L'\\');
        out += ch;
        slashes = 0;
    }
    return out.append(slashes * 2, L'\\') + L'"';
}

// SetupAction registers the standalone Agent globally. Use only the Desktop
// installer's own layout, never a custom backend or a portable build.
inline wstring desktopInstallRoot(const wstring& bin) {
    const auto root = parent(bin);
    if (_wcsicmp(bin.c_str(), (root + L"\\bin").c_str()) ||
        !PathIsDirectoryW((root + L"\\.desktop-uninstall").c_str())) return {};
    for (auto name : {L"\\CodexRM.exe", L"\\codexrm-agent.exe"}) {
        DWORD attr = GetFileAttributesW((bin + name).c_str());
        if (attr == INVALID_FILE_ATTRIBUTES || (attr & (FILE_ATTRIBUTE_DIRECTORY | FILE_ATTRIBUTE_REPARSE_POINT)))
            return {};
    }
    return root;
}

// installation.SyncInstalledVersion currently updates either existing Agent
// uninstall entry without checking InstallLocation. Fail closed on coexistence.
inline bool standaloneAgentAbsent() {
    for (auto entry : {L"CodexRM.Agent_is1", L"CodexRM"}) {
        const wstring path = wstring(L"Software\\Microsoft\\Windows\\CurrentVersion\\Uninstall\\") + entry;
        HKEY key = nullptr;
        LSTATUS status = RegOpenKeyExW(HKEY_CURRENT_USER, path.c_str(), 0, KEY_QUERY_VALUE, &key);
        if (status == ERROR_SUCCESS) RegCloseKey(key);
        if (status != ERROR_FILE_NOT_FOUND && status != ERROR_PATH_NOT_FOUND) return false;
    }
    return true;
}

class Backend {
    Handle job_, process_, input_, output_;
    HANDLE wait_ = nullptr;
    string line_;
    ULONGLONG deadline_ = 0;

    static VOID CALLBACK onExit(PVOID context, BOOLEAN) {
        // Only the window thread owns the WebView2 apartment and process handle.
        PostMessageW(static_cast<HWND>(context), exitedMessage, 0, 0);
    }

    struct Attributes {
        std::vector<unsigned char> storage;
        LPPROC_THREAD_ATTRIBUTE_LIST list = nullptr;
        Attributes() {
            SIZE_T bytes = 0;
            InitializeProcThreadAttributeList(nullptr, 2, 0, &bytes);
            storage.resize(bytes);
            auto p = reinterpret_cast<LPPROC_THREAD_ATTRIBUTE_LIST>(storage.data());
            if (!InitializeProcThreadAttributeList(p, 2, 0, &bytes))
                throw std::runtime_error("Cannot initialize backend process attributes");
            list = p;
        }
        ~Attributes() { DeleteProcThreadAttributeList(list); }
    };

    static wstring readyUrl(const Json& message) {
        if (message["type"].str() == "error")
            throw std::runtime_error("Backend startup failed. Check desktop-backend.log.");
        auto url = message["url"].str(), token = message["token"].str();
        constexpr std::string_view prefix = "http://127.0.0.1:";
        unsigned port = 0;
        if (message["type"].str() != "ready" || url.substr(0, prefix.size()) != prefix ||
            url.back() != '/' || token.size() != 64 ||
            token.find_first_not_of("0123456789abcdefABCDEF") != token.npos)
            throw std::runtime_error("Invalid backend handshake");
        const char* end = url.data() + url.size() - 1;
        auto parsed = std::from_chars(url.data() + prefix.size(), end, port);
        if (parsed.ec != std::errc{} || parsed.ptr != end || port < 1 || port > 65535 ||
            url[prefix.size()] == '0') throw std::runtime_error("Invalid backend port");
        return wide(url) + L"#token=" + wide(token);
    }
public:
    static constexpr UINT exitedMessage = WM_APP + 4;
    ~Backend() { stop(); }

    void start(const Options& opt, const wstring& stateDir) {
        wstring exe = opt.backend.empty() ? binaryDir() + L"\\codexrm-agent.exe" : opt.backend;
        // Pure remote client mode: never launches local Codex or local Agent on this PC.
        wstring command = quoteArg(exe) + L" --remote-client";
        if (opt.backend.empty() && !opt.mock) {
            const auto root = desktopInstallRoot(parent(exe));
            if (!root.empty() && standaloneAgentAbsent()) command += L" --update-dir " + quoteArg(root);
        }
        const wstring dataRoot = !opt.userData.empty() ? opt.userData : dataDir();
        command += L" --client-data-dir " + quoteArg(dataRoot);
        command += L" --client-state-dir " + quoteArg(stateDir);
        wstring web = opt.webDir.empty() ? binaryDir() + L"\\webview" : opt.webDir;
        command += L" --client-web-dir " + quoteArg(web);

        job_.reset(CreateJobObjectW(nullptr, nullptr));
        JOBOBJECT_EXTENDED_LIMIT_INFORMATION limits{};
        limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        if (!job_ || !SetInformationJobObject(job_.h, JobObjectExtendedLimitInformation, &limits, sizeof limits))
            throw std::runtime_error("Cannot create backend job");

        SECURITY_ATTRIBUTES sa{sizeof(sa), nullptr, TRUE};
        Handle childIn, childOut;
        if (!CreatePipe(&childIn.h, &input_.h, &sa, 0) || !CreatePipe(&output_.h, &childOut.h, &sa, 0) ||
            !SetHandleInformation(input_.h, HANDLE_FLAG_INHERIT, 0) ||
            !SetHandleInformation(output_.h, HANDLE_FLAG_INHERIT, 0))
            throw std::runtime_error("Cannot create backend pipes");
        if (!ensureDir(stateDir)) throw std::runtime_error("Cannot create desktop state directory");
        Handle log(CreateFileW((stateDir + L"\\desktop-backend.log").c_str(), FILE_APPEND_DATA,
                               FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, &sa,
                               OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL, nullptr));
        if (!log) throw std::runtime_error("Cannot open desktop-backend.log");

        // Attach at process creation. Even a host crash between CreateProcess
        // and the first instruction of the child cannot leave a detached child.
        Attributes attrs;
        HANDLE inherited[] = {childIn.h, childOut.h, log.h};
        if (!UpdateProcThreadAttribute(attrs.list, 0, PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
                                       inherited, sizeof inherited, nullptr, nullptr) ||
            !UpdateProcThreadAttribute(attrs.list, 0, PROC_THREAD_ATTRIBUTE_JOB_LIST,
                                       &job_.h, sizeof(HANDLE), nullptr, nullptr))
            throw std::runtime_error("Cannot assign backend job or pipes");
        STARTUPINFOEXW startup{};
        startup.StartupInfo.cb = sizeof startup;
        startup.StartupInfo.dwFlags = STARTF_USESTDHANDLES;
        startup.StartupInfo.hStdInput = childIn.h;
        startup.StartupInfo.hStdOutput = childOut.h;
        startup.StartupInfo.hStdError = log.h;
        startup.lpAttributeList = attrs.list;
        PROCESS_INFORMATION pi{};
        if (!CreateProcessW(exe.c_str(), command.data(), nullptr, nullptr, TRUE,
                            CREATE_NO_WINDOW | EXTENDED_STARTUPINFO_PRESENT, nullptr, nullptr,
                            &startup.StartupInfo, &pi))
            throw std::runtime_error("Cannot start codexrm-agent.exe");
        CloseHandle(pi.hThread);
        process_.reset(pi.hProcess);
        deadline_ = GetTickCount64() + 20000;
    }

    // Poll from the STA timer. Never block the UI waiting for a partial line.
    wstring poll() {
        if (GetTickCount64() >= deadline_) throw std::runtime_error("Backend startup timed out (20s)");
        DWORD available = 0;
        if (!PeekNamedPipe(output_.h, nullptr, 0, nullptr, &available, nullptr))
            throw std::runtime_error("Backend closed its startup pipe");
        if (!available) {
            if (WaitForSingleObject(process_.h, 0) != WAIT_TIMEOUT)
                throw std::runtime_error("Backend exited before ready");
            return {};
        }
        char buf[4096];
        DWORD n = 0;
        if (!ReadFile(output_.h, buf, std::min<DWORD>(available, sizeof buf), &n, nullptr))
            throw std::runtime_error("Cannot read backend startup pipe");
        line_.append(buf, n);
        if (line_.size() > 65536) throw std::runtime_error("Backend startup line too long");
        size_t eol = line_.find('\n');
        if (eol == string::npos) return {};
        output_.reset();
        auto message = Json::parse(std::string_view(line_).substr(0, eol));
        line_.clear();
        return readyUrl(message);
    }
    void watch(HWND hwnd) {
        if (!RegisterWaitForSingleObject(&wait_, process_.h, onExit, hwnd, INFINITE, WT_EXECUTEONLYONCE))
            throw std::runtime_error("Cannot monitor desktop backend");
    }
    bool exited(DWORD& code) const {
        return wait_ && WaitForSingleObject(process_.h, 0) == WAIT_OBJECT_0 &&
               GetExitCodeProcess(process_.h, &code);
    }
    void stop() {
        if (wait_) {
            UnregisterWaitEx(wait_, INVALID_HANDLE_VALUE);
            wait_ = nullptr;
        }
        input_.reset();
        output_.reset();
        if (process_) WaitForSingleObject(process_.h, 4000);
        if (job_) TerminateJobObject(job_.h, 1);
        process_.reset();
        job_.reset();
    }
};
