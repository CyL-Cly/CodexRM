#pragma once

#include <windows.h>
#include <wrl/client.h>
#include <WebView2.h>
#include <utility>

// MinGW-w64 provides EventToken.h and WRL::ComPtr but not WRL::Callback.
// Use the SDK's declared IIDs; no CINTERFACE mode or generated header edits.
using Microsoft::WRL::ComPtr;
namespace wv2 {
template<class Interface, class Fn, class Signature> class Callback;

template<class Interface, class Fn, class A, class B>
class Callback<Interface, Fn, HRESULT (STDMETHODCALLTYPE Interface::*)(A, B)> final
    : public Interface {
    ULONG refs_ = 1;
    IID iid_;
    Fn fn_;
public:
    Callback(REFIID iid, Fn fn) : iid_(iid), fn_(std::move(fn)) {}
    HRESULT STDMETHODCALLTYPE QueryInterface(REFIID id, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (id != IID_IUnknown && id != iid_) return E_NOINTERFACE;
        *out = static_cast<Interface*>(this);
        AddRef();
        return S_OK;
    }
    ULONG STDMETHODCALLTYPE AddRef() override { return InterlockedIncrement(&refs_); }
    ULONG STDMETHODCALLTYPE Release() override {
        ULONG refs = InterlockedDecrement(&refs_);
        if (!refs) delete this;
        return refs;
    }
    // All WebView2 event and completion handlers used here have two arguments.
    HRESULT STDMETHODCALLTYPE Invoke(A a, B b) noexcept override {
        try { return fn_(a, b); }
        catch (...) { return E_FAIL; }
    }
};

template<class Interface, class Fn>
ComPtr<Interface> callback(REFIID iid, Fn fn) {
    ComPtr<Interface> ptr;
    ptr.Attach(new Callback<Interface, Fn, decltype(&Interface::Invoke)>(iid, std::move(fn)));
    return ptr;
}
} // namespace wv2
