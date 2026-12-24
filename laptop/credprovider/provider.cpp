// Lock-screen plug-in ("credential provider") for Laptop Unlock.
//
// It shows nothing and offers nothing until the Laptop Unlock service, having
// verified the phone, sends the Windows sign-in over a SYSTEM-only pipe. It
// then submits that sign-in once. PIN, password and Windows Hello are untouched.
#define WIN32_NO_STATUS
#include <windows.h>
#undef WIN32_NO_STATUS
#include <ntstatus.h>
#define SECURITY_WIN32
#include <initguid.h>
#include <credentialprovider.h>
#include <ntsecapi.h>
#include <security.h>
#include <shlwapi.h>
#include <new>
#include <string>

// {6E0F2C7A-6E0B-4C39-9B1D-2F6A0B7C51D4}
static const GUID kClsid = {0x6e0f2c7a, 0x6e0b, 0x4c39, {0x9b, 0x1d, 0x2f, 0x6a, 0x0b, 0x7c, 0x51, 0xd4}};
static const wchar_t kPipe[] = L"\\\\.\\pipe\\LaptopUnlockCredential";

static HINSTANCE g_module;
static LONG g_refs;

struct Login {
    std::wstring domain, user, password;
    void wipe() {
        if (!password.empty()) SecureZeroMemory(&password[0], password.size() * sizeof(wchar_t));
        password.clear();
    }
    ~Login() { wipe(); }
};

static bool overlapped(HANDLE pipe, HANDLE stop, void *buf, DWORD n, bool write) {
    BYTE *p = static_cast<BYTE *>(buf);
    while (n) {
        OVERLAPPED o = {};
        o.hEvent = CreateEventW(nullptr, TRUE, FALSE, nullptr);
        if (!o.hEvent) return false;
        DWORD done = 0;
        BOOL ok = write ? WriteFile(pipe, p, n, nullptr, &o) : ReadFile(pipe, p, n, nullptr, &o);
        if (!ok && GetLastError() == ERROR_IO_PENDING) {
            HANDLE h[] = {o.hEvent, stop};
            if (WaitForMultipleObjects(2, h, FALSE, INFINITE) != WAIT_OBJECT_0) CancelIoEx(pipe, &o);
            ok = GetOverlappedResult(pipe, &o, &done, TRUE);
        } else if (ok) {
            ok = GetOverlappedResult(pipe, &o, &done, TRUE);
        }
        CloseHandle(o.hEvent);
        if (!ok || !done) return false;
        p += done;
        n -= done;
    }
    return true;
}

static bool readString(HANDLE pipe, HANDLE stop, std::wstring &s) {
    UINT32 n = 0;
    if (!overlapped(pipe, stop, &n, sizeof n, false) || n > 1024) return false;
    s.assign(n, L'\0');
    return n == 0 || overlapped(pipe, stop, &s[0], n * sizeof(wchar_t), false);
}

// Packs the sign-in the way LogonUI expects: one block, strings after the
// struct, string pointers stored as offsets.
static HRESULT pack(const Login &l, CREDENTIAL_PROVIDER_USAGE_SCENARIO cpus, BYTE **out, DWORD *size) {
    const std::wstring *src[] = {&l.domain, &l.user, &l.password};
    DWORD total = sizeof(KERB_INTERACTIVE_UNLOCK_LOGON);
    for (auto s : src) total += s->size() * sizeof(wchar_t);
    auto *k = static_cast<KERB_INTERACTIVE_UNLOCK_LOGON *>(CoTaskMemAlloc(total));
    if (!k) return E_OUTOFMEMORY;
    ZeroMemory(k, total);
    k->Logon.MessageType = cpus == CPUS_UNLOCK_WORKSTATION ? KerbWorkstationUnlockLogon : KerbInteractiveLogon;
    UNICODE_STRING *dst[] = {&k->Logon.LogonDomainName, &k->Logon.UserName, &k->Logon.Password};
    DWORD at = sizeof(*k);
    for (int i = 0; i < 3; i++) {
        USHORT cb = static_cast<USHORT>(src[i]->size() * sizeof(wchar_t));
        CopyMemory(reinterpret_cast<BYTE *>(k) + at, src[i]->data(), cb);
        dst[i]->Length = dst[i]->MaximumLength = cb;
        dst[i]->Buffer = reinterpret_cast<PWSTR>(static_cast<ULONG_PTR>(at));
        at += cb;
    }
    *out = reinterpret_cast<BYTE *>(k);
    *size = total;
    return S_OK;
}

static HRESULT negotiatePackage(ULONG *id) {
    HANDLE lsa;
    NTSTATUS st = LsaConnectUntrusted(&lsa);
    if (st < 0) return HRESULT_FROM_NT(st);
    char name[] = "Negotiate";
    LSA_STRING s = {sizeof(name) - 1, sizeof(name), name};
    st = LsaLookupAuthenticationPackage(lsa, &s, id);
    LsaDeregisterLogonProcess(lsa);
    return st < 0 ? HRESULT_FROM_NT(st) : S_OK;
}

class Provider;

template <class I> class Base : public I {
    LONG refs_ = 1;
public:
    Base() { InterlockedIncrement(&g_refs); }
    virtual ~Base() { InterlockedDecrement(&g_refs); }
    IFACEMETHODIMP_(ULONG) AddRef() override { return InterlockedIncrement(&refs_); }
    IFACEMETHODIMP_(ULONG) Release() override {
        LONG n = InterlockedDecrement(&refs_);
        if (!n) delete this;
        return n;
    }
    IFACEMETHODIMP QueryInterface(REFIID id, void **p) override {
        if (!p) return E_POINTER;
        *p = nullptr;
        if (id != IID_IUnknown && id != __uuidof(I)) return E_NOINTERFACE;
        *p = static_cast<I *>(this);
        AddRef();
        return S_OK;
    }
};

class Credential : public Base<ICredentialProviderCredential> {
    Provider *owner_;
public:
    explicit Credential(Provider *p);
    ~Credential() override;
    IFACEMETHODIMP Advise(ICredentialProviderCredentialEvents *) override { return S_OK; }
    IFACEMETHODIMP UnAdvise() override { return S_OK; }
    IFACEMETHODIMP SetSelected(BOOL *autoLogon) override { *autoLogon = TRUE; return S_OK; }
    IFACEMETHODIMP SetDeselected() override { return S_OK; }
    IFACEMETHODIMP GetFieldState(DWORD i, CREDENTIAL_PROVIDER_FIELD_STATE *s,
                                 CREDENTIAL_PROVIDER_FIELD_INTERACTIVE_STATE *is) override {
        if (i) return E_INVALIDARG;
        *s = CPFS_DISPLAY_IN_BOTH;
        *is = CPFIS_NONE;
        return S_OK;
    }
    IFACEMETHODIMP GetStringValue(DWORD i, PWSTR *s) override {
        return i ? E_INVALIDARG : SHStrDupW(L"Unlocked by phone", s);
    }
    IFACEMETHODIMP GetBitmapValue(DWORD, HBITMAP *) override { return E_NOTIMPL; }
    IFACEMETHODIMP GetCheckboxValue(DWORD, BOOL *, PWSTR *) override { return E_NOTIMPL; }
    IFACEMETHODIMP GetSubmitButtonValue(DWORD, DWORD *) override { return E_NOTIMPL; }
    IFACEMETHODIMP GetComboBoxValueCount(DWORD, DWORD *, DWORD *) override { return E_NOTIMPL; }
    IFACEMETHODIMP GetComboBoxValueAt(DWORD, DWORD, PWSTR *) override { return E_NOTIMPL; }
    IFACEMETHODIMP SetStringValue(DWORD, PCWSTR) override { return E_NOTIMPL; }
    IFACEMETHODIMP SetCheckboxValue(DWORD, BOOL) override { return E_NOTIMPL; }
    IFACEMETHODIMP SetComboBoxSelectedValue(DWORD, DWORD) override { return E_NOTIMPL; }
    IFACEMETHODIMP CommandLinkClicked(DWORD) override { return E_NOTIMPL; }
    IFACEMETHODIMP GetSerialization(CREDENTIAL_PROVIDER_GET_SERIALIZATION_RESPONSE *,
                                    CREDENTIAL_PROVIDER_CREDENTIAL_SERIALIZATION *, PWSTR *,
                                    CREDENTIAL_PROVIDER_STATUS_ICON *) override;
    IFACEMETHODIMP ReportResult(NTSTATUS, NTSTATUS, PWSTR *, CREDENTIAL_PROVIDER_STATUS_ICON *) override;
};

class Provider : public Base<ICredentialProvider> {
    CRITICAL_SECTION cs_;
    CREDENTIAL_PROVIDER_USAGE_SCENARIO cpus_ = CPUS_INVALID;
    ICredentialProviderEvents *events_ = nullptr;
    UINT_PTR ctx_ = 0;
    HANDLE stop_ = nullptr, thread_ = nullptr, pipe_ = INVALID_HANDLE_VALUE;
    Login login_;
    bool ready_ = false;

    static DWORD WINAPI run(void *p) { static_cast<Provider *>(p)->listen(); return 0; }

    void listen() {
        while (WaitForSingleObject(stop_, 0) == WAIT_TIMEOUT) {
            // SECURITY_IDENTIFICATION: whoever serves the pipe cannot act as us.
            HANDLE h = CreateFileW(kPipe, GENERIC_READ | GENERIC_WRITE, 0, nullptr, OPEN_EXISTING,
                                   FILE_FLAG_OVERLAPPED | SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION, nullptr);
            if (h == INVALID_HANDLE_VALUE) {
                WaitForSingleObject(stop_, 500);
                continue;
            }
            EnterCriticalSection(&cs_);
            pipe_ = h;
            LeaveCriticalSection(&cs_);
            for (;;) {
                Login l;
                if (!readString(h, stop_, l.domain) || !readString(h, stop_, l.user) || !readString(h, stop_, l.password)) break;
                EnterCriticalSection(&cs_);
                login_.wipe();
                login_.domain = l.domain;
                login_.user = l.user;
                login_.password = l.password;
                ready_ = true;
                ICredentialProviderEvents *e = events_;
                if (e) e->AddRef();
                UINT_PTR ctx = ctx_;
                LeaveCriticalSection(&cs_);
                if (e) {
                    e->CredentialsChanged(ctx);
                    e->Release();
                }
            }
            EnterCriticalSection(&cs_);
            pipe_ = INVALID_HANDLE_VALUE;
            LeaveCriticalSection(&cs_);
            CloseHandle(h);
        }
    }

public:
    Provider() { InitializeCriticalSection(&cs_); }
    ~Provider() override { UnAdvise(); DeleteCriticalSection(&cs_); }

    IFACEMETHODIMP SetUsageScenario(CREDENTIAL_PROVIDER_USAGE_SCENARIO c, DWORD) override {
        if (c != CPUS_LOGON && c != CPUS_UNLOCK_WORKSTATION) return E_NOTIMPL;
        cpus_ = c;
        return S_OK;
    }
    IFACEMETHODIMP SetSerialization(const CREDENTIAL_PROVIDER_CREDENTIAL_SERIALIZATION *) override { return E_NOTIMPL; }
    IFACEMETHODIMP Advise(ICredentialProviderEvents *e, UINT_PTR ctx) override {
        UnAdvise();
        e->AddRef();
        events_ = e;
        ctx_ = ctx;
        stop_ = CreateEventW(nullptr, TRUE, FALSE, nullptr);
        if (stop_) thread_ = CreateThread(nullptr, 0, run, this, 0, nullptr);
        return thread_ ? S_OK : HRESULT_FROM_WIN32(GetLastError());
    }
    IFACEMETHODIMP UnAdvise() override {
        EnterCriticalSection(&cs_);
        ICredentialProviderEvents *e = events_;
        events_ = nullptr;
        LeaveCriticalSection(&cs_);
        if (stop_) SetEvent(stop_);
        if (thread_) {
            // Keep pumping COM: the worker may be inside a call back to this thread.
            DWORD i;
            CoWaitForMultipleHandles(0, INFINITE, 1, &thread_, &i);
            WaitForSingleObject(thread_, INFINITE);
            CloseHandle(thread_);
            thread_ = nullptr;
        }
        if (stop_) { CloseHandle(stop_); stop_ = nullptr; }
        if (e) e->Release();
        EnterCriticalSection(&cs_);
        login_.wipe();
        ready_ = false;
        LeaveCriticalSection(&cs_);
        return S_OK;
    }
    IFACEMETHODIMP GetFieldDescriptorCount(DWORD *n) override { *n = 1; return S_OK; }
    IFACEMETHODIMP GetFieldDescriptorAt(DWORD i, CREDENTIAL_PROVIDER_FIELD_DESCRIPTOR **d) override {
        if (i) return E_INVALIDARG;
        auto *f = static_cast<CREDENTIAL_PROVIDER_FIELD_DESCRIPTOR *>(CoTaskMemAlloc(sizeof(**d)));
        if (!f) return E_OUTOFMEMORY;
        ZeroMemory(f, sizeof *f);
        f->cpft = CPFT_LARGE_TEXT;
        HRESULT hr = SHStrDupW(L"Laptop Unlock", &f->pszLabel);
        if (FAILED(hr)) { CoTaskMemFree(f); return hr; }
        *d = f;
        return S_OK;
    }
    IFACEMETHODIMP GetCredentialCount(DWORD *n, DWORD *def, BOOL *autoLogon) override {
        EnterCriticalSection(&cs_);
        *n = ready_ ? 1 : 0;
        *def = ready_ ? 0 : CREDENTIAL_PROVIDER_NO_DEFAULT;
        *autoLogon = ready_;
        LeaveCriticalSection(&cs_);
        return S_OK;
    }
    IFACEMETHODIMP GetCredentialAt(DWORD i, ICredentialProviderCredential **c) override {
        if (i) return E_INVALIDARG;
        *c = new (std::nothrow) Credential(this);
        return *c ? S_OK : E_OUTOFMEMORY;
    }

    // Gives the sign-in away once; a second attempt needs the phone again.
    HRESULT take(BYTE **buf, DWORD *size) {
        EnterCriticalSection(&cs_);
        HRESULT hr = ready_ ? pack(login_, cpus_, buf, size) : S_FALSE;
        login_.wipe();
        ready_ = false;
        LeaveCriticalSection(&cs_);
        return hr;
    }
    void reportFailure(NTSTATUS st) {
        EnterCriticalSection(&cs_);
        UINT32 v = static_cast<UINT32>(st);
        if (pipe_ != INVALID_HANDLE_VALUE && stop_) overlapped(pipe_, stop_, &v, sizeof v, true);
        LeaveCriticalSection(&cs_);
    }
};

Credential::Credential(Provider *p) : owner_(p) { owner_->AddRef(); }
Credential::~Credential() { owner_->Release(); }

IFACEMETHODIMP Credential::GetSerialization(CREDENTIAL_PROVIDER_GET_SERIALIZATION_RESPONSE *r,
                                            CREDENTIAL_PROVIDER_CREDENTIAL_SERIALIZATION *s, PWSTR *text,
                                            CREDENTIAL_PROVIDER_STATUS_ICON *icon) {
    *r = CPGSR_NO_CREDENTIAL_NOT_FINISHED;
    *text = nullptr;
    *icon = CPSI_NONE;
    ZeroMemory(s, sizeof *s);
    ULONG package;
    HRESULT hr = negotiatePackage(&package);
    if (FAILED(hr)) return hr;
    hr = owner_->take(&s->rgbSerialization, &s->cbSerialization);
    if (hr != S_OK) return hr;
    s->ulAuthenticationPackage = package;
    s->clsidCredentialProvider = kClsid;
    *r = CPGSR_RETURN_CREDENTIAL_FINISHED;
    return S_OK;
}

IFACEMETHODIMP Credential::ReportResult(NTSTATUS st, NTSTATUS, PWSTR *text, CREDENTIAL_PROVIDER_STATUS_ICON *icon) {
    *text = nullptr;
    *icon = CPSI_NONE;
    if (st < 0) owner_->reportFailure(st);
    return S_OK;
}

class Factory : public Base<IClassFactory> {
public:
    IFACEMETHODIMP CreateInstance(IUnknown *outer, REFIID id, void **p) override {
        if (outer) return CLASS_E_NOAGGREGATION;
        auto *o = new (std::nothrow) Provider;
        if (!o) return E_OUTOFMEMORY;
        HRESULT hr = o->QueryInterface(id, p);
        o->Release();
        return hr;
    }
    IFACEMETHODIMP LockServer(BOOL lock) override {
        lock ? InterlockedIncrement(&g_refs) : InterlockedDecrement(&g_refs);
        return S_OK;
    }
};

extern "C" HRESULT WINAPI DllGetClassObject(REFCLSID c, REFIID id, void **p) {
    if (c != kClsid) return CLASS_E_CLASSNOTAVAILABLE;
    auto *f = new (std::nothrow) Factory;
    if (!f) return E_OUTOFMEMORY;
    HRESULT hr = f->QueryInterface(id, p);
    f->Release();
    return hr;
}
extern "C" HRESULT WINAPI DllCanUnloadNow() { return g_refs ? S_FALSE : S_OK; }
extern "C" BOOL WINAPI DllMain(HINSTANCE h, DWORD why, void *) {
    if (why == DLL_PROCESS_ATTACH) { g_module = h; DisableThreadLibraryCalls(h); }
    return TRUE;
}
