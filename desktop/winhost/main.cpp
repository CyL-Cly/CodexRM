#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#include "wv2_compat.h"
#include "backend.h"
#include "shell.h"
#include <dwmapi.h>
#include <windowsx.h>
#include <deque>
#include <cstring>

#define AS_TEXT_IMPL(v) #v
#define AS_TEXT(v) AS_TEXT_IMPL(v)
#define WV_CALLBACK(Type, ...) wv2::callback<Type>(IID_##Type, __VA_ARGS__).Get()

namespace {
constexpr char version[] = AS_TEXT(DESKTOP_VERSION);
constexpr wchar_t windowClass[] = L"CodexRM.Desktop.Window";
constexpr wchar_t senderClass[] = L"CodexRM.Desktop.PairingSender";
constexpr ULONG_PTR pairMessage = 0x43524D31; // CRM1, cbData is UTF-8 bytes without a terminator.
constexpr UINT activateInstance = WM_USER + 101;
constexpr UINT dispatchBridge = WM_APP + 2;
constexpr UINT shutdownHost = WM_APP + 3;
constexpr UINT_PTR smokeTimer = 1, backendTimer = 2;
constexpr COLORREF darkColor = RGB(24, 24, 24);
constexpr COLORREF lightColor = RGB(250, 250, 250);

wstring instanceScope(const Options& opt) {
    auto dir = binaryDir() + L"|" + absolute(opt.stateDir());
    CharLowerBuffW(dir.data(), DWORD(dir.size()));
    uint64_t hash = 14695981039346656037ull;
    for (wchar_t ch : dir) { hash ^= uint64_t(ch); hash *= 1099511628211ull; }
    wchar_t hex[24];
    swprintf_s(hex, L"%016llx", static_cast<unsigned long long>(hash));
    return wstring(L"Local\\CodexRM.Desktop.Instance.") + hex;
}

bool isOwnHostWindow(HWND hwnd, const wchar_t* expectedClass) {
    wchar_t name[64]{};
    if (!GetClassNameW(hwnd, name, int(std::size(name))) || wcscmp(name, expectedClass)) return false;
    DWORD pid = 0;
    GetWindowThreadProcessId(hwnd, &pid);
    if (!pid || pid == GetCurrentProcessId()) return false;
    Handle process(OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, FALSE, pid));
    if (!process) return false;
    wchar_t path[32768]{};
    DWORD n = DWORD(std::size(path));
    if (!QueryFullProcessImageNameW(process.h, 0, path, &n) ||
        _wcsicmp(path, (binaryDir() + L"\\CodexRM.exe").c_str())) return false;

    // A different Windows account can launch the same installed binary.
    struct User { TOKEN_USER info; BYTE sid[SECURITY_MAX_SID_SIZE]; } local{}, remote{};
    Handle ours, theirs;
    DWORD bytes = 0;
    return OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &ours.h) &&
           OpenProcessToken(process.h, TOKEN_QUERY, &theirs.h) &&
           GetTokenInformation(ours.h, TokenUser, &local, sizeof local, &bytes) &&
           GetTokenInformation(theirs.h, TokenUser, &remote, sizeof remote, &bytes) &&
           EqualSid(local.info.User.Sid, remote.info.User.Sid);
}

bool sendCopy(HWND target, HWND sender, const COPYDATASTRUCT* data, UINT timeout) {
    DWORD_PTR result = 0;
    // Leave sent messages enabled: the receiving host confirms the exact payload
    // with our short-lived sender window while this call is in progress.
    return SendMessageTimeoutW(target, WM_COPYDATA, reinterpret_cast<WPARAM>(sender),
                               reinterpret_cast<LPARAM>(data), SMTO_ABORTIFHUNG | SMTO_ERRORONEXIT,
                               timeout, &result) && result == TRUE;
}

struct PairSender {
    HWND target;
    const string& link;

    static LRESULT CALLBACK procedure(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
        if (msg == WM_NCCREATE) {
            auto params = reinterpret_cast<CREATESTRUCTW*>(lp)->lpCreateParams;
            SetWindowLongPtrW(hwnd, GWLP_USERDATA, reinterpret_cast<LONG_PTR>(params));
        } else if (msg == WM_COPYDATA) {
            auto self = reinterpret_cast<PairSender*>(GetWindowLongPtrW(hwnd, GWLP_USERDATA));
            auto data = reinterpret_cast<const COPYDATASTRUCT*>(lp);
            return self && self->target == reinterpret_cast<HWND>(wp) && data && data->dwData == pairMessage &&
                   data->lpData && data->cbData == self->link.size() &&
                   std::memcmp(data->lpData, self->link.data(), data->cbData) == 0;
        }
        return DefWindowProcW(hwnd, msg, wp, lp);
    }
    bool forward() {
        WNDCLASSW cls{};
        cls.lpfnWndProc = procedure;
        cls.lpszClassName = senderClass;
        cls.hInstance = GetModuleHandleW(nullptr);
        if (!validPairLink(link) || !RegisterClassW(&cls)) return false;
        HWND sender = CreateWindowExW(0, senderClass, nullptr, 0, 0, 0, 0, 0, HWND_MESSAGE,
                                      nullptr, cls.hInstance, this);
        if (!sender) return false;
        COPYDATASTRUCT data{pairMessage, DWORD(link.size()), const_cast<char*>(link.data())};
        bool ok = sendCopy(target, sender, &data, 3000);
        DestroyWindow(sender);
        return ok;
    }
};

bool chinese() { return PRIMARYLANGID(GetUserDefaultUILanguage()) == LANG_CHINESE; }
bool systemDark() {
    DWORD light = 1, size = sizeof light;
    RegGetValueW(HKEY_CURRENT_USER, L"Software\\Microsoft\\Windows\\CurrentVersion\\Themes\\Personalize",
                 L"AppsUseLightTheme", RRF_RT_REG_DWORD, nullptr, &light, &size);
    return !light;
}
string osVersion() {
    OSVERSIONINFOW info{};
    info.dwOSVersionInfoSize = sizeof info;
    if (!GetVersionExW(&info)) return "Windows";
    return "Windows " + std::to_string(info.dwMajorVersion) + "." +
           std::to_string(info.dwMinorVersion) + "." + std::to_string(info.dwBuildNumber);
}

class Runtime {
    HMODULE dll_ = nullptr;
    template<class Fn> void load(Fn& out, const char* name) {
        FARPROC address = GetProcAddress(dll_, name);
        static_assert(sizeof out == sizeof address);
        std::memcpy(&out, &address, sizeof out);
    }
public:
    decltype(&CreateCoreWebView2EnvironmentWithOptions) create = nullptr;
    string installed;
    bool init() {
        dll_ = LoadLibraryExW((binaryDir() + L"\\WebView2Loader.dll").c_str(), nullptr,
                              LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32);
        if (!dll_) return false;
        decltype(&GetAvailableCoreWebView2BrowserVersionString) probe = nullptr;
        load(probe, "GetAvailableCoreWebView2BrowserVersionString");
        load(create, "CreateCoreWebView2EnvironmentWithOptions");
        TaskString value;
        if (!probe || !create || FAILED(probe(nullptr, &value.p)) || !value.p || !*value.p) return false;
        installed = utf8(value.get());
        return true;
    }
    ~Runtime() { if (dll_) FreeLibrary(dll_); }
};

class Desktop {
    const Options& opt;
    const Runtime& runtime;
    HWND hwnd = nullptr;
    HICON icon = nullptr;
    HBRUSH brush = nullptr;
    UINT taskbarCreated = RegisterWindowMessageW(L"TaskbarCreated");
    bool dark = true, focused = false, toTray = true, quitting = false, maximized = false;
    bool reported = false, pageLoaded = false, backendExited = false, initialNavigated = false;
    int exitCode = 0;
    wstring placementFile, scope;
    UINT64 navigationId = 0;
    Destination page;
    Backend backend;
    shell::Tray tray;
    ComPtr<ICoreWebView2Environment> environment;
    ComPtr<ICoreWebView2Controller> controller;
    ComPtr<ICoreWebView2> web;
    std::deque<Json> pending;
    std::deque<string> pendingPairLinks;

    int scale(int n) const { return MulDiv(n, GetDpiForWindow(hwnd), 96); }
    COLORREF background() const { return dark ? darkColor : lightColor; }
    bool zoomed() const { return IsIconic(hwnd) ? maximized : !!IsZoomed(hwnd); }
    void setTheme(bool useDark) {
        dark = useDark;
        BOOL immersive = dark;
        DWM_WINDOW_CORNER_PREFERENCE corners = DWMWCP_ROUND;
        COLORREF border = dark ? RGB(55,55,55) : RGB(210,210,210), caption = background();
        DwmSetWindowAttribute(hwnd, DWMWA_USE_IMMERSIVE_DARK_MODE, &immersive, sizeof immersive);
        DwmSetWindowAttribute(hwnd, DWMWA_WINDOW_CORNER_PREFERENCE, &corners, sizeof corners);
        DwmSetWindowAttribute(hwnd, DWMWA_BORDER_COLOR, &border, sizeof border);
        DwmSetWindowAttribute(hwnd, DWMWA_CAPTION_COLOR, &caption, sizeof caption);
        if (brush) DeleteObject(brush);
        brush = CreateSolidBrush(caption);
        InvalidateRect(hwnd, nullptr, TRUE);
        ComPtr<ICoreWebView2Controller2> colors;
        if (controller && SUCCEEDED(controller->QueryInterface(IID_ICoreWebView2Controller2,
                                      reinterpret_cast<void**>(colors.GetAddressOf())))) {
            COREWEBVIEW2_COLOR color{255, GetRValue(caption), GetGValue(caption), GetBValue(caption)};
            colors->put_DefaultBackgroundColor(color);
        }
    }
    void sizeView() {
        if (!controller) return;
        RECT r{};
        GetClientRect(hwnd, &r);
        // Leave a real non-client hit target around the child HWND.
        if (!IsZoomed(hwnd)) InflateRect(&r, -scale(6), -scale(6));
        controller->put_Bounds(r);
        controller->put_IsVisible(IsWindowVisible(hwnd) && !IsIconic(hwnd));
    }
    LRESULT hitTest(LPARAM coords) const {
        POINT p{GET_X_LPARAM(coords), GET_Y_LPARAM(coords)};
        ScreenToClient(hwnd, &p);
        RECT r{};
        GetClientRect(hwnd, &r);
        if (!IsZoomed(hwnd)) {
            int b = scale(6);
            bool l = p.x < b, t = p.y < b, right = p.x >= r.right - b, bottom = p.y >= r.bottom - b;
            if (t) return l ? HTTOPLEFT : right ? HTTOPRIGHT : HTTOP;
            if (bottom) return l ? HTBOTTOMLEFT : right ? HTBOTTOMRIGHT : HTBOTTOM;
            if (l || right) return l ? HTLEFT : HTRIGHT;
        }
        // Once mounted, WebView2 receives titlebar input. Only HTML drag
        // regions initiate window:startDrag, leaving interactive controls alone.
        if (!controller && p.y < scale(44) && p.x < r.right - scale(144)) return HTCAPTION;
        return HTCLIENT;
    }
    void show() {
        ShowWindow(hwnd, IsIconic(hwnd) ? SW_RESTORE : maximized ? SW_SHOWMAXIMIZED : SW_SHOW);
        SetForegroundWindow(hwnd);
        if (controller) controller->MoveFocus(COREWEBVIEW2_MOVE_FOCUS_REASON_PROGRAMMATIC);
    }
    void savePlacement() {
        if (placementFile.empty()) return;
        WINDOWPLACEMENT wp{};
        wp.length = sizeof wp;
        if (!GetWindowPlacement(hwnd, &wp)) return;
        RECT r = wp.rcNormalPosition;
        saveJson(placementFile, Obj{{"x", int(r.left)}, {"y", int(r.top)}, {"width", int(r.right-r.left)},
                                   {"height", int(r.bottom-r.top)}, {"maximized", maximized}});
    }
    void restorePlacement() {
        if (placementFile.empty()) return;
        Json saved = readPlacement(placementFile);
        int x = saved["x"].integer(), y = saved["y"].integer();
        int w = saved["width"].integer(), h = saved["height"].integer();
        if (x < -100000 || x > 100000 || y < -100000 || y > 100000 ||
            w < 400 || h < 300 || w > 32768 || h > 32768) return;
        RECT rect{x,y,x+w,y+h};
        MONITORINFO mi{};
        mi.cbSize = sizeof mi;
        if (!GetMonitorInfoW(MonitorFromRect(&rect, MONITOR_DEFAULTTONEAREST), &mi)) return;
        // WINDOWPLACEMENT coordinates are relative to the monitor workspace.
        const RECT& work = mi.rcWork;
        w = std::min<int>(w, work.right - work.left);
        h = std::min<int>(h, work.bottom - work.top);
        x = std::clamp<int>(x + work.left - mi.rcMonitor.left, work.left, work.right - w);
        y = std::clamp<int>(y + work.top - mi.rcMonitor.top, work.top, work.bottom - h);
        maximized = saved["maximized"].boolean();
        SetWindowPos(hwnd, nullptr, x, y, w, h, SWP_NOACTIVATE | SWP_NOZORDER);
    }

    void post(const Json& json) {
        if (web) web->PostWebMessageAsJson(wide(json.dump()).c_str());
    }
    void push(const char* name, Obj data) { post(Obj{{"event", name}, {"payload", std::move(data)}}); }
    bool onShell() const {
        TaskString source;
        return web && SUCCEEDED(web->get_Source(&source.p)) && page.allows(source.get());
    }
    void deliverPairLinks() {
        if (quitting || navigationId || !pageLoaded || pendingPairLinks.empty() || !onShell()) return;
        while (!pendingPairLinks.empty()) {
            const auto& link = pendingPairLinks.front();
            push("app:deepLink", {{"url", link}});
            // The currently shipped overlay listens for the original event.
            push("deep:link", {{"input", link}});
            pendingPairLinks.pop_front();
        }
    }
    LRESULT acceptPairLink(HWND sender, const COPYDATASTRUCT* data) {
        if (quitting || scope.empty() || !data || data->dwData != pairMessage || !data->lpData ||
            !data->cbData || data->cbData > maxPairLinkBytes || pendingPairLinks.size() >= 16) return FALSE;
        std::string_view link(static_cast<const char*>(data->lpData), data->cbData);
        // wParam alone is not proof of origin. Require the same user's sender
        // executable and confirmation of these bytes for this destination.
        if (!validPairLink(link) || !isOwnHostWindow(sender, senderClass) ||
            !sendCopy(sender, hwnd, data, 750)) return FALSE;
        pendingPairLinks.emplace_back(link);
        // Return from synchronous IPC before invoking WebView2 on the UI thread.
        PostMessageW(hwnd, activateInstance, 0, 0);
        return TRUE;
    }
    void state() { push("window:state", {{"maximized", zoomed()}, {"focused", focused}}); }
    void trayAction(LPARAM event) {
        UINT cmd;
        if (event == WM_LBUTTONUP || event == NIN_BALLOONUSERCLICK) cmd = shell::Tray::show;
        else if (event == WM_RBUTTONUP) cmd = tray.menu();
        else return;
        if (!cmd) return;
        if (cmd == shell::Tray::quit) { quit(); return; }
        auto thread = event == NIN_BALLOONUSERCLICK ? tray.takeThread() : string{};
        auto devId = event == NIN_BALLOONUSERCLICK ? tray.takeDevice() : string{};
        show();
        const char* action = cmd == shell::Tray::newThread ? "new-thread" :
                             cmd == shell::Tray::transfers ? "transfers" :
                             cmd == shell::Tray::settings ? "settings" : "show";
        Obj data{{"action", action}};
        if (!thread.empty()) data["threadId"] = std::move(thread);
        if (!devId.empty()) data["deviceId"] = std::move(devId);
        push("tray:action", std::move(data));
    }
    void quit() {
        if (quitting) return;
        quitting = true;
        PostMessageW(hwnd, shutdownHost, 0, 0);
    }
    void finish(const Json& report) {
        if (reported || opt.report.empty()) return;
        reported = true;
        KillTimer(hwnd, smokeTimer);
        exitCode = saveJson(opt.report, report) && report["ok"].boolean() ? 0 : 1;
        quit();
    }
    void fail(const char* message) {
        if (quitting) return;
        exitCode = 1;
        if (!opt.report.empty()) finish(Obj{{"ok", false}, {"errors", Json::Array{message}}});
        else {
            quit();
            MessageBoxW(hwnd, wide(message).c_str(), L"CodexRM Desktop", MB_ICONERROR | MB_OK);
        }
    }
    void close(bool force) {
        if (!force && toTray && tray.active() && opt.report.empty()) {
            savePlacement();
            ShowWindow(hwnd, SW_HIDE);
        } else quit();
    }

    void onBackendExit() {
        DWORD code = 0;
        if (quitting || backendExited || !backend.exited(code)) return;
        backendExited = true;
        tray.update(Obj{{"status", "attention"}, {"tooltip", chinese() ?
            u8"CodexRM · 后端已退出" : "CodexRM · Backend stopped"}});
        push("backend:exited", {{"exitCode", code}});
        // The ready handshake can precede WebView creation or the first page load.
        if (!pageLoaded) fail(chinese() ? u8"后端在页面加载完成前已退出，请重新启动 CodexRM Desktop。" :
                                         "Backend stopped during startup. Reopen CodexRM Desktop.");
    }

    Json action(std::string_view name, const Json& p) {
        if (name == "window:minimize") ShowWindow(hwnd, SW_MINIMIZE);
        else if (name == "window:show") { show(); }
        else if (name == "window:toggleMaximize") {
            ShowWindow(hwnd, IsZoomed(hwnd) ? SW_RESTORE : SW_MAXIMIZE);
            return Obj{{"maximized", zoomed()}};
        } else if (name == "window:close") close(p["forceQuit"].boolean());
        else if (name == "window:startDrag") {
            POINT point{};
            if ((GetAsyncKeyState(VK_LBUTTON) & 0x8000) && GetCursorPos(&point)) {
                ReleaseCapture();
                PostMessageW(hwnd, WM_NCLBUTTONDOWN, HTCAPTION, MAKELPARAM(point.x, point.y));
            }
        } else if (name == "window:setTitle") {
            auto title = wide(p["title"].str());
            SetWindowTextW(hwnd, title.empty() ? L"CodexRM" : title.c_str());
        } else if (name == "window:setTheme") {
            auto theme = p["theme"].str();
            if (theme != "dark" && theme != "light") throw std::invalid_argument("Invalid window theme");
            setTheme(theme == "dark");
        } else if (name == "window:getState") {
            BOOL fullscreen = FALSE;
            web->get_ContainsFullScreenElement(&fullscreen);
            return Obj{{"maximized", zoomed()}, {"focused", focused}, {"fullscreen", !!fullscreen},
                       {"minimizeToTray", toTray && tray.active()}, {"version", version},
                       {"webview2Version", runtime.installed}, {"osVersion", osVersion()},
                       {"smokeTest", !opt.report.empty()}};
        } else if (name == "window:setMinimizeToTray") {
            if (!p["enabled"].isBool()) throw std::invalid_argument("Expected enabled flag");
            toTray = p["enabled"].boolean();
        } else if (name == "dialog:pickFolder" || name == "dialog:pickFiles") {
            return shell::pick(hwnd, p, name == "dialog:pickFolder");
        } else if (name == "dialog:saveFile") {
            return shell::pickSave(hwnd, p);
        } else if (name == "shell:openExternal") {
            if (!shell::external(hwnd, wide(p["url"].str()))) throw std::runtime_error("URL blocked or unavailable");
        } else if (name == "shell:openPath" || name == "shell:revealPath") {
            if (!shell::path(hwnd, wide(p["path"].str()), name == "shell:revealPath"))
                throw std::runtime_error("Path blocked or unavailable");
        } else if (name == "app:notify") {
            return Obj{{"ok", true}, {"shown", tray.notify(p)}};
        } else if (name == "app:setTrayState") {
            if (!backendExited) tray.update(p);
        } else if (name == "app:openDevTools") {
            if (FAILED(web->OpenDevToolsWindow())) throw std::runtime_error("Cannot open DevTools");
        } else if (name == "app:quit") quit();
        else if (name == "app:smokeReport") {
            if (opt.report.empty()) throw std::runtime_error("Smoke mode is disabled");
            if (!p["ok"].isBool()) fail("Invalid smoke report");
            else if (opt.url.empty() && p.dump().find(utf8(page.url.substr(page.url.rfind(L'=') + 1))) != string::npos)
                fail("Smoke report contained session information");
            else finish(p);
        } else throw std::invalid_argument("Unknown action");
        return Obj{{"ok", true}};
    }
    void receive(ICoreWebView2WebMessageReceivedEventArgs* args) {
        TaskString source, text;
        if (FAILED(args->get_Source(&source.p)) || !page.allows(source.get()) || pending.size() >= 256) return;
        // Both the contract's JSON.stringify form and structured objects work.
        if (FAILED(args->TryGetWebMessageAsString(&text.p)) &&
            FAILED(args->get_WebMessageAsJson(&text.p))) return;
        if (!text.p || wcslen(text.p) > 2 * 1024 * 1024) return;
        auto msg = Json::parse(utf8(text.p));
        if (!msg.isObject() || !msg["action"].isString()) return;
        pending.emplace_back(std::move(msg));
        // File pickers run their own modal loop; unwind the WebView2 callback first.
        PostMessageW(hwnd, dispatchBridge, 0, 0);
    }
    void dispatch() {
        if (quitting || pending.empty()) return;
        auto msg = std::move(pending.front());
        pending.pop_front();
        if (!onShell()) return;
        const auto& id = msg["id"];
        if (id.isObject() || (!id.isString() && !id.isNumber() && id.dump() != "null")) return;
        try {
            auto result = action(msg["action"].str(), msg["payload"]);
            post(Obj{{"id", id}, {"ok", true}, {"result", std::move(result)}});
        } catch (const std::exception& e) {
            post(Obj{{"id", id}, {"ok", false}, {"error", e.what()}});
        }
    }
    bool configure() {
        ComPtr<ICoreWebView2Settings> settings;
        if (FAILED(web->get_Settings(settings.GetAddressOf()))) return false;
        settings->put_IsWebMessageEnabled(TRUE);
        settings->put_AreDefaultScriptDialogsEnabled(FALSE);
        settings->put_AreDefaultContextMenusEnabled(opt.devtools);
        settings->put_IsStatusBarEnabled(FALSE);
        settings->put_IsZoomControlEnabled(FALSE);
        settings->put_AreHostObjectsAllowed(FALSE);
        settings->put_AreDevToolsEnabled(TRUE);
        ComPtr<ICoreWebView2Settings3> keys;
        if (SUCCEEDED(settings->QueryInterface(IID_ICoreWebView2Settings3,
                                              reinterpret_cast<void**>(keys.GetAddressOf()))))
            keys->put_AreBrowserAcceleratorKeysEnabled(opt.devtools);

        EventRegistrationToken token{};
        // WebView2 can start a document request before navigation cancellation.
        // Suppress it too, without interfering with fetches or asset requests.
        if (FAILED(web->AddWebResourceRequestedFilter(L"*", COREWEBVIEW2_WEB_RESOURCE_CONTEXT_DOCUMENT)))
            return false;
        HRESULT hr = web->add_WebResourceRequested(WV_CALLBACK(ICoreWebView2WebResourceRequestedEventHandler,
            [this](auto*, auto* args) {
                ComPtr<ICoreWebView2WebResourceRequest> request;
                TaskString uri;
                if (SUCCEEDED(args->get_Request(request.GetAddressOf())) && SUCCEEDED(request->get_Uri(&uri.p))) {
                    const auto target = uri.get();
                    if (page.allows(target) || page.allowsFrame(target)) return S_OK;
                }
                ComPtr<ICoreWebView2WebResourceResponse> blocked;
                HRESULT result = environment->CreateWebResourceResponse(
                    nullptr, 204, L"No Content", L"Cache-Control: no-store", blocked.GetAddressOf());
                return FAILED(result) ? result : args->put_Response(blocked.Get());
            }), &token);
        if (FAILED(hr)) return false;
        hr = web->add_NavigationStarting(WV_CALLBACK(ICoreWebView2NavigationStartingEventHandler,
            [this](auto*, auto* args) {
                args->put_Cancel(TRUE);
                TaskString uri;
                if (SUCCEEDED(args->get_Uri(&uri.p)) && page.allows(uri.get()) &&
                    SUCCEEDED(args->get_NavigationId(&navigationId))) {
                    pending.clear();
                    args->put_Cancel(FALSE);
                }
                return S_OK;
            }), &token);
        if (FAILED(hr)) return false;
        // A denied redirect leaves the old shell in place. Only forget it
        // once a new document actually begins replacing it.
        hr = web->add_ContentLoading(WV_CALLBACK(ICoreWebView2ContentLoadingEventHandler,
            [this](auto*, auto* args) {
                UINT64 id = 0;
                if (SUCCEEDED(args->get_NavigationId(&id)) && id == navigationId) pageLoaded = false;
                return S_OK;
            }), &token);
        if (FAILED(hr)) return false;
        hr = web->add_NavigationCompleted(WV_CALLBACK(ICoreWebView2NavigationCompletedEventHandler,
            [this](auto*, auto* args) {
                UINT64 id = 0;
                if (FAILED(args->get_NavigationId(&id)) || id != navigationId) return S_OK;
                navigationId = 0;
                BOOL success = FALSE;
                pageLoaded = (pageLoaded || (SUCCEEDED(args->get_IsSuccess(&success)) && success)) && onShell();
                deliverPairLinks();
                return S_OK;
            }), &token);
        if (FAILED(hr)) return false;
        hr = web->add_FrameNavigationStarting(WV_CALLBACK(ICoreWebView2NavigationStartingEventHandler,
            [this](auto*, auto* args) {
                args->put_Cancel(TRUE);
                TaskString uri;
                if (SUCCEEDED(args->get_Uri(&uri.p)) && page.allowsFrame(uri.get()))
                    args->put_Cancel(FALSE);
                return S_OK;
            }), &token);
        if (FAILED(hr)) return false;
        hr = web->add_NewWindowRequested(WV_CALLBACK(ICoreWebView2NewWindowRequestedEventHandler,
            [this](auto*, auto* args) {
                args->put_Handled(TRUE);
                TaskString uri;
                if (SUCCEEDED(args->get_Uri(&uri.p))) shell::external(hwnd, uri.get());
                return S_OK;
            }), &token);
        if (FAILED(hr)) return false;
        hr = web->add_WebMessageReceived(WV_CALLBACK(ICoreWebView2WebMessageReceivedEventHandler,
            [this](auto*, auto* args) {
                if (!quitting) receive(args);
                return S_OK;
            }), &token);
        if (FAILED(hr)) return false;
        web->add_WindowCloseRequested(WV_CALLBACK(ICoreWebView2WindowCloseRequestedEventHandler,
            [this](auto*, auto*) { PostMessageW(hwnd, WM_CLOSE, 0, 0); return S_OK; }), &token);
        web->add_ProcessFailed(WV_CALLBACK(ICoreWebView2ProcessFailedEventHandler,
            [this](auto*, auto* args) {
                COREWEBVIEW2_PROCESS_FAILED_KIND kind{};
                if (SUCCEEDED(args->get_ProcessFailedKind(&kind)) &&
                    (kind == COREWEBVIEW2_PROCESS_FAILED_KIND_BROWSER_PROCESS_EXITED ||
                     kind == COREWEBVIEW2_PROCESS_FAILED_KIND_RENDER_PROCESS_EXITED))
                    fail("WebView2 process exited unexpectedly");
                return S_OK;
            }), &token);
        return true;
    }

    void attach(ICoreWebView2Controller* view) {
        controller = view;
        if (FAILED(controller->get_CoreWebView2(web.GetAddressOf())) || !configure()) {
            fail("Cannot configure WebView2");
            return;
        }
        setTheme(dark);
        sizeView();
        if (opt.devtools) web->OpenDevToolsWindow();
        // FrameNavigationStarting has no sandbox flags. Only an opaque-origin
        // child may run frame content. Cancel renderer-initiated departures
        // early too, including about:srcdoc which has no network request.
        wstring script = LR"JS(
            if (self !== top) {
                if (self.origin !== 'null') self.stop();
            } else {
                self.navigation?.addEventListener('navigate', e => {
                    if (!e.cancelable) return;
                    const u = new URL(e.destination.url);
                    if (u.origin !== location.origin || !['/', '/index.html'].includes(u.pathname))
                        e.preventDefault();
                });
            }
        )JS";
        if (!opt.report.empty()) script += L"if (self === top) self.__CODEXRM_SMOKE_TEST__ = true;";
        HRESULT hr = web->AddScriptToExecuteOnDocumentCreated(
            script.c_str(),
            WV_CALLBACK(ICoreWebView2AddScriptToExecuteOnDocumentCreatedCompletedHandler,
            [this](HRESULT status, LPCWSTR) {
                if (quitting) return S_OK;
                if (FAILED(status) || !web) {
                    fail("Cannot initialize desktop page");
                    return S_OK;
                }
                // In-place patched chunks keep upstream filenames, so drop stale HTTP cache
                // entries (never cookies/localStorage) and navigate whether or not CDP succeeds.
                HRESULT cacheHr = web->CallDevToolsProtocolMethod(
                    L"Network.clearBrowserCache", L"{}",
                    WV_CALLBACK(ICoreWebView2CallDevToolsProtocolMethodCompletedHandler,
                        [this](HRESULT, LPCWSTR) -> HRESULT {
                            navigateDesktopOnce();
                            return S_OK;
                        }));
                if (FAILED(cacheHr)) navigateDesktopOnce();
                return S_OK;
            }));
        if (FAILED(hr)) fail("Cannot initialize desktop page");
    }
    void navigateDesktopOnce() {
        if (quitting || initialNavigated) return;
        initialNavigated = true;
        if (!web || FAILED(web->Navigate(page.url.c_str())))
            fail("Cannot navigate to the desktop page");
    }
    void startView(wstring url) {
        page.set(std::move(url));
        // Apply before the browser process creates its first surface.
        SetEnvironmentVariableW(L"WEBVIEW2_DEFAULT_BACKGROUND_COLOR", L"FF181818");
        auto profile = opt.profileDir();
        if (!ensureDir(profile)) throw std::runtime_error("Cannot create WebView2 profile");
        HRESULT hr = runtime.create(nullptr, profile.c_str(), nullptr,
            WV_CALLBACK(ICoreWebView2CreateCoreWebView2EnvironmentCompletedHandler,
            [this](HRESULT result, ICoreWebView2Environment* env) {
                if (quitting) return S_OK;
                environment = env;
                if (FAILED(result) || !env || FAILED(env->CreateCoreWebView2Controller(hwnd,
                    WV_CALLBACK(ICoreWebView2CreateCoreWebView2ControllerCompletedHandler,
                    [this](HRESULT status, ICoreWebView2Controller* view) {
                        if (!quitting) {
                            if (FAILED(status) || !view) fail("Cannot create WebView2 controller");
                            else attach(view);
                        }
                        return S_OK;
                    })))) fail("Cannot initialize WebView2 environment");
                return S_OK;
            }));
        if (FAILED(hr)) fail("Cannot start WebView2");
    }

    LRESULT message(UINT msg, WPARAM wp, LPARAM lp) {
        if (msg == taskbarCreated && !opt.noTray) {
            if (!tray.add(hwnd, icon) && !IsWindowVisible(hwnd)) show();
            return 0;
        }
        switch (msg) {
        case WM_NCCALCSIZE: {
            // A maximized thick-frame window normally extends past the work
            // area. Constrain only the client area, preserving native snap.
            auto rect = reinterpret_cast<RECT*>(lp);
            if (IsZoomed(hwnd)) {
                MONITORINFO mi{};
                mi.cbSize = sizeof mi;
                if (GetMonitorInfoW(MonitorFromWindow(hwnd, MONITOR_DEFAULTTONEAREST), &mi))
                    *rect = mi.rcWork;
                else {
                    int pad = GetSystemMetrics(SM_CXPADDEDBORDER);
                    InflateRect(rect, -GetSystemMetrics(SM_CXFRAME)-pad, -GetSystemMetrics(SM_CYFRAME)-pad);
                }
            }
            return 0;
        }
        case WM_NCHITTEST: return hitTest(lp);
        case WM_GETMINMAXINFO: {
            auto limits = reinterpret_cast<MINMAXINFO*>(lp);
            limits->ptMinTrackSize = {scale(680), scale(440)};
            return 0;
        }
        case WM_ERASEBKGND: {
            RECT r{};
            GetClientRect(hwnd, &r);
            FillRect(reinterpret_cast<HDC>(wp), &r, brush ? brush : GetSysColorBrush(COLOR_WINDOWFRAME));
            return 1;
        }
        case WM_DPICHANGED: {
            const auto& r = *reinterpret_cast<const RECT*>(lp);
            SetWindowPos(hwnd, nullptr, r.left, r.top, r.right-r.left, r.bottom-r.top,
                         SWP_NOACTIVATE | SWP_NOZORDER);
            sizeView();
            return 0;
        }
        case WM_SIZE:
            if (wp != SIZE_MINIMIZED) maximized = wp == SIZE_MAXIMIZED;
            sizeView();
            state();
            return 0;
        case WM_MOVE:
            if (controller) controller->NotifyParentWindowPositionChanged();
            break;
        case WM_SHOWWINDOW:
            if (controller) controller->put_IsVisible(wp && !IsIconic(hwnd));
            break;
        case WM_ACTIVATE:
            focused = LOWORD(wp) != WA_INACTIVE;
            state();
            push("app:focus", {{"focused", focused}});
            break;
        case WM_SETFOCUS:
            if (controller) controller->MoveFocus(COREWEBVIEW2_MOVE_FOCUS_REASON_PROGRAMMATIC);
            break;
        case WM_SETTINGCHANGE:
            if (lp && !_wcsicmp(reinterpret_cast<LPCWSTR>(lp), L"ImmersiveColorSet"))
                push("theme:system", {{"dark", systemDark()}});
            break;
        case WM_TIMER:
            if (quitting) return 0;
            if (wp == smokeTimer) fail("Frontend smoke report timed out (60s)");
            if (wp == backendTimer && page.url.empty()) {
                auto url = backend.poll();
                if (!url.empty()) {
                    KillTimer(hwnd, backendTimer);
                    backend.watch(hwnd);
                    startView(std::move(url));
                }
            }
            return 0;
        case Backend::exitedMessage: onBackendExit(); return 0;
        case shell::Tray::message: trayAction(lp); return 0;
        case WM_COPYDATA: return acceptPairLink(reinterpret_cast<HWND>(wp), reinterpret_cast<const COPYDATASTRUCT*>(lp));
        case activateInstance: show(); deliverPairLinks(); return 0;
        case dispatchBridge: dispatch(); return 0;
        case WM_CLOSE: close(false); return 0;
        case WM_QUERYENDSESSION: savePlacement(); return TRUE;
        case WM_ENDSESSION: if (wp) quit(); return 0;
        case shutdownHost:
        case WM_DESTROY:
            quitting = true;
            PostQuitMessage(exitCode);
            return 0;
        }
        return DefWindowProcW(hwnd, msg, wp, lp);
    }
    static LRESULT CALLBACK procedure(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
        auto self = reinterpret_cast<Desktop*>(GetWindowLongPtrW(hwnd, GWLP_USERDATA));
        if (msg == WM_NCCREATE) {
            self = static_cast<Desktop*>(reinterpret_cast<CREATESTRUCTW*>(lp)->lpCreateParams);
            self->hwnd = hwnd;
            SetWindowLongPtrW(hwnd, GWLP_USERDATA, reinterpret_cast<LONG_PTR>(self));
        }
        if (!self) return DefWindowProcW(hwnd, msg, wp, lp);
        try { return self->message(msg, wp, lp); }
        catch (const std::exception& e) { self->fail(e.what()); return 0; }
    }
public:
    Desktop(const Options& o, const Runtime& r, wstring name) : opt(o), runtime(r), scope(std::move(name)) {
        if (!o.pairLink.empty()) pendingPairLinks.push_back(o.pairLink);
    }
    ~Desktop() {
        quitting = true;
        tray.remove();
        if (controller) controller->Close();
        web.Reset();
        controller.Reset();
        backend.stop();
        if (hwnd) {
            if (!scope.empty()) RemovePropW(hwnd, scope.c_str());
            DestroyWindow(hwnd);
        }
        if (brush) DeleteObject(brush);
    }
    int run(HINSTANCE instance) {
        icon = LoadIconW(instance, MAKEINTRESOURCEW(101));
        WNDCLASSEXW cls{};
        cls.cbSize = sizeof cls;
        cls.lpfnWndProc = procedure;
        cls.hInstance = instance;
        cls.hIcon = cls.hIconSm = icon;
        cls.hCursor = LoadCursorW(nullptr, IDC_ARROW);
        cls.lpszClassName = windowClass;
        if (!RegisterClassExW(&cls)) throw std::runtime_error("Cannot register desktop window");
        RECT work{};
        SystemParametersInfoW(SPI_GETWORKAREA, 0, &work, 0);
        int w = std::min<int>(MulDiv(1280, GetDpiForSystem(), 96), work.right - work.left);
        int h = std::min<int>(MulDiv(840, GetDpiForSystem(), 96), work.bottom - work.top);
        if (!CreateWindowExW(0, windowClass, L"CodexRM", WS_OVERLAPPEDWINDOW | WS_CLIPCHILDREN,
                             (work.right+work.left-w)/2, (work.bottom+work.top-h)/2,
                             w, h, nullptr, nullptr, instance, this))
            throw std::runtime_error("Cannot create desktop window");
        if (!scope.empty() && !SetPropW(hwnd, scope.c_str(), reinterpret_cast<HANDLE>(1)))
            throw std::runtime_error("Cannot register desktop instance");
        setTheme(true);
        if (opt.persist()) {
            placementFile = opt.stateDir() + L"\\window.json";
            restorePlacement();
        }
        if (!opt.noTray) tray.add(hwnd, icon);
        if (!opt.hidden || !tray.active() || !opt.report.empty()) show();
        if (!opt.report.empty() && !SetTimer(hwnd, smokeTimer, 60000, nullptr))
            throw std::runtime_error("Cannot start smoke timer");
        if (opt.url.empty()) {
            backend.start(opt, opt.stateDir());
            if (!SetTimer(hwnd, backendTimer, 25, nullptr)) throw std::runtime_error("Cannot start backend timer");
        } else startView(opt.url);

        MSG msg{};
        int result;
        while ((result = GetMessageW(&msg, nullptr, 0, 0)) > 0) {
            TranslateMessage(&msg);
            DispatchMessageW(&msg);
        }
        if (!opt.report.empty() && !reported) finish(Obj{{"ok", false}, {"errors", Json::Array{"Closed before report"}}});
        savePlacement();
        return result < 0 ? 1 : exitCode;
    }
};

bool existingInstance(Handle& mutex, const wstring& name, const string& link) {
    HANDLE handle = CreateMutexW(nullptr, FALSE, name.c_str());
    bool existing = GetLastError() == ERROR_ALREADY_EXISTS;
    if (!handle) throw std::runtime_error("Cannot create instance mutex");
    mutex.reset(handle);
    if (!existing) return false;
    for (int i = 0; i < 40; ++i) {
        HWND prev = nullptr;
        while ((prev = FindWindowExW(nullptr, prev, windowClass, nullptr)) != nullptr) {
            if (GetPropW(prev, name.c_str()) && isOwnHostWindow(prev, windowClass)) {
                DWORD pid = 0;
                GetWindowThreadProcessId(prev, &pid);
                AllowSetForegroundWindow(pid);
                if (link.empty()) PostMessageW(prev, activateInstance, 0, 0);
                else if (!PairSender{prev, link}.forward()) {
                    PostMessageW(prev, activateInstance, 0, 0);
                    throw std::runtime_error("Cannot forward pairing link to the running desktop");
                }
                return true;
            }
        }
        Sleep(50);
    }
    throw std::runtime_error("Desktop is starting or shutting down");
}
} // namespace

int WINAPI wWinMain(HINSTANCE instance, HINSTANCE, PWSTR, int) {
    Options opt;
    Runtime runtime;
    HRESULT init = CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE);
    struct Apartment {
        HRESULT status;
        ~Apartment() { if (SUCCEEDED(status)) CoUninitialize(); }
    } apartment{init};
    try {
        int argc = 0;
        auto args = CommandLineToArgvW(GetCommandLineW(), &argc);
        if (!args) return 1;
        std::unique_ptr<wchar_t*, decltype(&LocalFree)> argv(args, LocalFree);
        opt.parse(argc, args);
        bool available = runtime.init();
        if (opt.version) {
            auto output = Json(Obj{{"versionName", version}, {"webview2Runtime", runtime.installed}}).dump() + "\n";
            DWORD written = 0;
            WriteFile(GetStdHandle(STD_OUTPUT_HANDLE), output.data(), DWORD(output.size()), &written, nullptr);
            return 0;
        }
        if (!available) {
            if (!opt.report.empty()) throw std::runtime_error("WebView2 Runtime or loader is missing");
            MessageBoxW(nullptr, chinese()
                ? L"未检测到 Microsoft Edge WebView2 运行时。请确认 WebView2Loader.dll 位于程序目录，并从微软网站安装运行时。\nhttps://developer.microsoft.com/microsoft-edge/webview2/"
                : L"Microsoft Edge WebView2 Runtime is unavailable. Check WebView2Loader.dll beside CodexRM.exe and install the Runtime from Microsoft.\nhttps://developer.microsoft.com/microsoft-edge/webview2/",
                L"CodexRM Desktop", MB_ICONERROR | MB_OK);
            return 1;
        }
        if (FAILED(init)) throw std::runtime_error("Cannot initialize COM");
        Handle mutex;
        const auto scope = opt.multi ? wstring{} : instanceScope(opt);
        if (!scope.empty() && existingInstance(mutex, scope, opt.pairLink)) {
            if (!opt.report.empty()) throw std::runtime_error("Already running. Use --allow-multi for isolated tests.");
            return 0;
        }
        Desktop desktop(opt, runtime, scope);
        return desktop.run(instance);
    } catch (const std::exception& error) {
        if (!opt.report.empty()) saveJson(opt.report, Obj{{"ok", false}, {"errors", Json::Array{error.what()}}});
        else MessageBoxW(nullptr, wide(error.what()).c_str(), L"CodexRM Desktop", MB_ICONERROR | MB_OK);
        return 1;
    }
}
