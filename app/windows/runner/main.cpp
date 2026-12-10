#include <flutter/dart_project.h>
#include <flutter/flutter_view_controller.h>
#include <windows.h>

#include <string>

#include "app_links/app_links_plugin_c_api.h"
#include "flutter_window.h"
#include "utils.h"

namespace {

// SetValue writes value as the string value name of key; nullptr names the
// key's default value.
void SetValue(HKEY key, const wchar_t* name, const std::wstring& value) {
  ::RegSetValueExW(key, name, 0, REG_SZ,
                   reinterpret_cast<const BYTE*>(value.c_str()),
                   static_cast<DWORD>((value.size() + 1) * sizeof(wchar_t)));
}

// RegisterLinkScheme makes this executable the current user's handler of
// dalbang:// links, as an unpackaged app must do itself: the links that open
// a bot's chat, and where an organisation's sign-in returns to the app. It
// writes under HKEY_CURRENT_USER, which needs no elevation.
void RegisterLinkScheme() {
  wchar_t exe[MAX_PATH];
  const DWORD length = ::GetModuleFileNameW(nullptr, exe, MAX_PATH);
  // A path MAX_PATH long was cut short, and would register no executable.
  if (length == 0 || length == MAX_PATH) {
    return;
  }
  HKEY scheme;
  if (::RegCreateKeyExW(HKEY_CURRENT_USER, L"Software\\Classes\\dalbang", 0,
                        nullptr, 0, KEY_WRITE, nullptr, &scheme,
                        nullptr) != ERROR_SUCCESS) {
    return;
  }
  SetValue(scheme, nullptr, L"URL:dalbang");
  SetValue(scheme, L"URL Protocol", L"");
  HKEY command;
  if (::RegCreateKeyExW(scheme, L"shell\\open\\command", 0, nullptr, 0,
                        KEY_WRITE, nullptr, &command,
                        nullptr) == ERROR_SUCCESS) {
    SetValue(command, nullptr, L"\"" + std::wstring(exe) + L"\" \"%1\"");
    ::RegCloseKey(command);
  }
  ::RegCloseKey(scheme);
}

}  // namespace

int APIENTRY wWinMain(_In_ HINSTANCE instance, _In_opt_ HINSTANCE prev,
                      _In_ wchar_t *command_line, _In_ int show_command) {
  // A link, such as a sign-in's return, goes to the running app, which holds
  // the sign-in's verifier, and this second instance ends.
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
