// Test stand-in for LogonUI: loads the plug-in, waits for the service to
// deliver a sign-in, prints what Windows would receive, then reports failure.
#define WIN32_NO_STATUS
#include <windows.h>
#undef WIN32_NO_STATUS
#include <ntstatus.h>
#define SECURITY_WIN32
#include <initguid.h>
#include <credentialprovider.h>
#include <ntsecapi.h>
#include <cstdio>
#include <string>

static const GUID kClsid = {0x6e0f2c7a, 0x6e0b, 0x4c39, {0x9b, 0x1d, 0x2f, 0x6a, 0x0b, 0x7c, 0x51, 0xd4}};

struct Events : ICredentialProviderEvents {
    HANDLE changed = CreateEventW(nullptr, FALSE, FALSE, nullptr);
    LONG refs = 1;
    IFACEMETHODIMP QueryInterface(REFIID, void **p) override { *p = this; AddRef(); return S_OK; }
    IFACEMETHODIMP_(ULONG) AddRef() override { return InterlockedIncrement(&refs); }
    IFACEMETHODIMP_(ULONG) Release() override { return InterlockedDecrement(&refs); }
    IFACEMETHODIMP CredentialsChanged(UINT_PTR ctx) override { if (ctx == 42) SetEvent(changed); return S_OK; }
};

#define CHECK(x) do { if (!(x)) { printf("FAIL line %d: %s\n", __LINE__, #x); return 1; } } while (0)

int main(int, char **argv) {
    CHECK(SUCCEEDED(CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED)));
    HMODULE m = LoadLibraryA(argv[1]);
    CHECK(m);
    auto get = reinterpret_cast<HRESULT(WINAPI *)(REFCLSID, REFIID, void **)>(reinterpret_cast<void *>(GetProcAddress(m, "DllGetClassObject")));
    auto unload = reinterpret_cast<HRESULT(WINAPI *)()>(reinterpret_cast<void *>(GetProcAddress(m, "DllCanUnloadNow")));
    CHECK(get && unload);
    IClassFactory *f;
    CHECK(get(kClsid, IID_IClassFactory, (void **)&f) == S_OK);
    ICredentialProvider *p;
    CHECK(f->CreateInstance(nullptr, __uuidof(ICredentialProvider), (void **)&p) == S_OK);
    f->Release();
    CHECK(p->SetUsageScenario(CPUS_CREDUI, 0) == E_NOTIMPL);
    CHECK(p->SetUsageScenario(CPUS_UNLOCK_WORKSTATION, 0) == S_OK);
    Events ev;
    CHECK(p->Advise(&ev, 42) == S_OK);
    DWORD n, def; BOOL autoLogon;
    CHECK(p->GetCredentialCount(&n, &def, &autoLogon) == S_OK && n == 0 && !autoLogon);
    printf("ready\n"); fflush(stdout);
    CHECK(WaitForSingleObject(ev.changed, 20000) == WAIT_OBJECT_0);
    CHECK(p->GetCredentialCount(&n, &def, &autoLogon) == S_OK && n == 1 && def == 0 && autoLogon);
    ICredentialProviderCredential *c;
    CHECK(p->GetCredentialAt(0, &c) == S_OK);
    CREDENTIAL_PROVIDER_GET_SERIALIZATION_RESPONSE r;
    CREDENTIAL_PROVIDER_CREDENTIAL_SERIALIZATION s;
    PWSTR text; CREDENTIAL_PROVIDER_STATUS_ICON icon;
    HRESULT hr = c->GetSerialization(&r, &s, &text, &icon);
    if (hr != S_OK) { printf("FAIL serialization %#lx\n", (unsigned long)hr); return 1; }
    CHECK(r == CPGSR_RETURN_CREDENTIAL_FINISHED && s.clsidCredentialProvider == kClsid);
    auto *k = reinterpret_cast<KERB_INTERACTIVE_UNLOCK_LOGON *>(s.rgbSerialization);
    CHECK(k->Logon.MessageType == KerbWorkstationUnlockLogon);
    auto str = [&](UNICODE_STRING &u) {
        std::string o;
        auto *w = reinterpret_cast<unsigned short *>(s.rgbSerialization + reinterpret_cast<ULONG_PTR>(u.Buffer));
        for (int i = 0; i < u.Length / 2; i++) { char b[8]; sprintf(b, "%04x", w[i]); o += b; }
        return o;
    };
    printf("got %s %s %s\n", str(k->Logon.LogonDomainName).c_str(), str(k->Logon.UserName).c_str(), str(k->Logon.Password).c_str());
    auto end = reinterpret_cast<ULONG_PTR>(k->Logon.Password.Buffer) + k->Logon.Password.Length;
    CHECK(end == s.cbSerialization);
    CoTaskMemFree(s.rgbSerialization);
    // One approval, one attempt.
    CHECK(p->GetCredentialCount(&n, &def, &autoLogon) == S_OK && n == 0);
    CHECK(c->GetSerialization(&r, &s, &text, &icon) == S_FALSE && r == CPGSR_NO_CREDENTIAL_NOT_FINISHED);
    CHECK(c->ReportResult(STATUS_LOGON_FAILURE, 0, &text, &icon) == S_OK);
    c->Release();
    CHECK(p->UnAdvise() == S_OK);
    p->Release();
    CHECK(ev.refs == 1);
    CHECK(unload() == S_OK);
    printf("done\n");
    return 0;
}
