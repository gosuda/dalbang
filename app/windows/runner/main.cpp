#include <app_links/app_links_plugin_c_api.h>
#include <flutter/dart_project.h>
#include <flutter/flutter_view_controller.h>
#include <windows.h>

#include <string>

#include "app_links/app_links_plugin_c_api.h"
#include "flutter_window.h"
#include "utils.h"

namespace {

// RegisterLinkScheme makes this executable the handler of dalbang:// links
// for the signed-in Windows user, as an unpackaged app must do itself. It
// writes under HKEY_CURRENT_USER, which needs no elevation.
void RegisterLinkScheme() {
  wchar_t path[MAX_PATH];
  const DWORD length = ::GetModuleFileNameW(nullptr, path, MAX_PATH);
  if (length == 0 || length == MAX_PATH) {
    return;
  }
  const std::wstring command = L"\"" + std::wstring(path, length) + L"\" \"%1\"";
  const std::wstring description = L"URL:dalbang";
  HKEY scheme;
  if (::RegCreateKeyExW(HKEY_CURRENT_USER, L"Software\\Classes\\dalbang", 0,
                        nullptr, 0, KEY_WRITE, nullptr, &scheme,
                        nullptr) != ERROR_SUCCESS) {
    return;
  }
  ::RegSetValueExW(scheme, nullptr, 0, REG_SZ,
                   reinterpret_cast<const BYTE*>(description.c_str()),
                   static_cast<DWORD>((description.size() + 1) * sizeof(wchar_t)));
  ::RegSetValueExW(scheme, L"URL Protocol", 0, REG_SZ,
                   reinterpret_cast<const BYTE*>(L""), sizeof(wchar_t));
  ::RegSetKeyValueW(scheme, L"shell\\open\\command", nullptr, REG_SZ,
                    command.c_str(),
                    static_cast<DWORD>((command.size() + 1) * sizeof(wchar_t)));
  ::RegCloseKey(scheme);
}

}  // namespace

int APIENTRY wWinMain(_In_ HINSTANCE instance, _In_opt_ HINSTANCE prev,
                      _In_ wchar_t *command_line, _In_ int show_command) {
  // A link opened while the app runs, such as a sign-in's return, goes to the
  // running window, which holds the sign-in's verifier, and this second
  // process ends.
  if (SendAppLinkToInstance()) {
    return EXIT_SUCCESS;
  }
  RegisterLinkScheme();

  // Attach to console when present (e.g., 'flutter run') or create a
  // new console when running with a debugger.
  if (!::AttachConsole(ATTACH_PARENT_PROCESS) && ::IsDebuggerPresent()) {
    CreateAndAttachConsole();
  }

  // Initialize COM, so that it is available for use in the library and/or
  // plugins.
  ::CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED);

  flutter::DartProject project(L"data");

  std::vector<std::string> command_line_arguments =
      GetCommandLineArguments();

  project.set_dart_entrypoint_arguments(std::move(command_line_arguments));

  FlutterWindow window(project);
  Win32Window::Point origin(10, 10);
  Win32Window::Size size(1280, 720);
  if (!window.Create(L"dalbang", origin, size)) {
    return EXIT_FAILURE;
  }
  window.SetQuitOnClose(true);

  ::MSG msg;
  while (::GetMessage(&msg, nullptr, 0, 0)) {
    ::TranslateMessage(&msg);
    ::DispatchMessage(&msg);
  }

  ::CoUninitialize();
  return EXIT_SUCCESS;
}
