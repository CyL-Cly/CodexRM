#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#include "native_util.h"
#include <cassert>
#include <cstdio>

static void rejectDestination(const wstring& url) {
    Destination page;
    try { page.set(url); }
    catch (const std::invalid_argument&) { return; }
    assert(false && "accepted a non-shell launch URL");
}

int main(int argc, char** argv) {
    const wstring origin = L"http://127.0.0.1:43123";
    Destination page;
    page.set(origin + L"/#start");
    assert(page.allows(origin) && page.allows(origin + L"/?view=client#ready"));
    assert(page.allows(origin + L"/index.html#ready"));
    for (auto path : {L"/api/client/transfers/123/file", L"/api/client/transfers/123/file?preview=1",
                      L"/download/test.html", L"/files/doc.svg", L"/assets/app.js", L"//index.html",
                      L"/index.html/extra", L"/index.html%2f..", L"/%2e%2e/index.html", L"/%69ndex.html",
                      L"/\\index.html", L":80/", L"@localhost/", L".invalid/", L"4/"}) {
        assert(!page.allows(origin + path));
        assert(!page.allowsFrame(origin + path));
        rejectDestination(origin + path);
    }
    for (auto url : {L"about:srcdoc", L"about:blank", L"file:///C:/index.html", L"https://example.invalid/",
                     L"http://127.0.0.1:0/", L"http://127.0.0.1:65536/", L"http://:80/", L"data:text/html,x",
                     L"blob:http://127.0.0.1:43123/id"}) {
        assert(!page.allows(url));
        rejectDestination(url);
    }
    const auto frame = origin + L"/api/client/visualization/frame?ticket=fixture";
    assert(!page.allows(frame) && page.allowsFrame(frame));
    assert(page.allowsFrame(L"about:srcdoc") && page.allowsFrame(L"about:blank"));
    assert(!page.allowsFrame(L"blob:" + origin + L"/id"));
    assert(!page.allowsFrame(L"http://localhost:43123/api/client/visualization/frame"));
    page.set(L"http://localhost:80/");
    assert(page.allows(L"http://localhost/index.html"));
    page.set(L"https://[::1]:443/");
    assert(page.allows(L"https://[::1]/") && !page.allows(L"https://[::1]:444/"));

    const string prefix = "codexrm://";
    auto full = prefix + string(maxPairLinkBytes - prefix.size(), 'a');
    assert(validPairLink(full) && !validPairLink(full + 'a'));
    assert(validPairLink(u8"CoDeXrM://pair?case=中文"));
    for (const auto& bad : {"https://example.invalid", "javascript:example", "file:///example",
                            "codexrm://", "codexrm://invalid\n", "codexrm://a b", "codexrm://a\\b",
                            "codexrm://\xc0\x80", "codexrm://\xed\xa0\x80"}) assert(!validPairLink(bad));
    assert(!validPairLink(prefix + string("a\0b", 3)));

    Options o;
    wchar_t exe[] = L"CodexRM.exe", dataFlag[] = L"--user-data-dir", data[] = L"test profile",
            cfgFlag[] = L"--config", config[] = L"profile-b\\settings.json",
            linkFlag[] = L"--pair-link", bad[] = L"https://example.invalid", good[] = L"codexrm://pair";
    LPWSTR first[] = {exe, dataFlag, data, linkFlag, bad};
    o.parse(int(std::size(first)), first);
    assert(o.pairLink.empty() && o.clientDataDir() == absolute(data) && o.profileDir() == absolute(data));
    assert(o.stateDir() == absolute(data) + L"\\.state");
    LPWSTR second[] = {exe, cfgFlag, config, good};
    o.parse(int(std::size(second)), second);
    assert(o.stateDir() == absolute(L"profile-b") && o.profileDir() == absolute(data));
    assert(o.pairLink == "codexrm://pair");
    Options configOnly;
    configOnly.parse(int(std::size(second)), second);
    assert(configOnly.clientDataDir() == absolute(L"profile-b"));
    assert(configOnly.profileDir() == absolute(L"profile-b\\WebView2"));
    if (argc == 3) assert(installationSuffix(wide(argv[1])) == L"." + wide(argv[2]));
    std::puts("native_util: PASS");
}
