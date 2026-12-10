#include "my_application.h"

#include <flutter_linux/flutter_linux.h>
#include <gio/gdesktopappinfo.h>

#include <cerrno>
#include <cstring>
#include <string>

#include "flutter/generated_plugin_registrant.h"

struct _MyApplication {
  GtkApplication parent_instance;
  char** dart_entrypoint_arguments;
};

G_DEFINE_TYPE(MyApplication, my_application, GTK_TYPE_APPLICATION)

// Called when first Flutter frame received.
static void first_frame_cb(MyApplication* self, FlView* view) {
  gtk_widget_show(gtk_widget_get_toplevel(GTK_WIDGET(view)));
}

// Implements GApplication::activate.
static void my_application_activate(GApplication* application) {
  MyApplication* self = MY_APPLICATION(application);

  // One instance: a second launch, such as a dalbang:// link or a sign-in's
  // return, activates the running app, which shows its window again; the link
  // reaches it through app_links.
  GList* windows = gtk_application_get_windows(GTK_APPLICATION(application));
  if (windows != nullptr) {
    gtk_window_present(GTK_WINDOW(windows->data));
    return;
  }

  GtkWindow* window =
      GTK_WINDOW(gtk_application_window_new(GTK_APPLICATION(application)));
  gtk_window_set_default_size(window, 1280, 720);

  // If you want to use a header bar, uncomment the following lines.
  // Header bars are commonly used in GNOME based desktop environments and
  // allow additional widgets to be added to the title bar.
  // See https://docs.gtk.org/gtk3/class.HeaderBar.html
  // GtkHeaderBar* header_bar = GTK_HEADER_BAR(gtk_header_bar_new());
  // gtk_widget_show(GTK_WIDGET(header_bar));
  // gtk_header_bar_set_show_close_button(header_bar, TRUE);
  // gtk_window_set_titlebar(window, GTK_WIDGET(header_bar));

  gtk_window_set_title(window, "dalbang");

  g_autoptr(FlDartProject) project = fl_dart_project_new();
  fl_dart_project_set_dart_entrypoint_arguments(
      project, self->dart_entrypoint_arguments);

  FlView* view = fl_view_new(project);
  GdkRGBA background_color;
  // Background defaults to black, override it here if necessary, e.g. #00000000
  // for transparent.
  gdk_rgba_parse(&background_color, "#000000");
  fl_view_set_background_color(view, &background_color);
  gtk_widget_show(GTK_WIDGET(view));
  gtk_container_add(GTK_CONTAINER(window), GTK_WIDGET(view));

  // Show the window when Flutter renders.
  // Requires the view to be realized so we can start rendering.
  g_signal_connect_swapped(view, "first-frame", G_CALLBACK(first_frame_cb),
                           self);
  gtk_widget_realize(GTK_WIDGET(view));

  fl_register_plugins(FL_PLUGIN_REGISTRY(view));

  gtk_widget_grab_focus(GTK_WIDGET(view));
}

// Implements GApplication::local_command_line.
static gboolean my_application_local_command_line(GApplication* application,
                                                  gchar*** arguments,
                                                  int* exit_status) {
  MyApplication* self = MY_APPLICATION(application);
  // Strip out the first argument as it is the binary name.
  self->dart_entrypoint_arguments = g_strdupv(*arguments + 1);

  g_autoptr(GError) error = nullptr;
  if (!g_application_register(application, nullptr, &error)) {
    g_warning("Failed to register: %s", error->message);
    *exit_status = 1;
    return TRUE;
  }

  g_application_activate(application);
  *exit_status = 0;

  // Not handled here: FALSE passes the command line, and with it a dalbang://
  // link, on to the running instance when there is one, where app_links reads
  // it.
  return FALSE;
}

// exec_argument is path as one argument of a desktop entry's Exec key, as
// the Desktop Entry Specification quotes it: in double quotes, with ", `, $
// and \ escaped by a backslash. GKeyFile then escapes each backslash once
// more, as the specification's string values need. path holds no %.
static std::string exec_argument(const char* path) {
  std::string quoted = "\"";
  for (const char* c = path; *c != '\0'; ++c) {
    switch (*c) {
      case '"':
      case '`':
      case '$':
      case '\\':
        quoted += '\\';
        break;
    }
    quoted += *c;
  }
  return quoted + "\"";
}

// register_link_handler makes this executable the current user's handler of
// dalbang:// links: a desktop entry named for the application ID, which
// passes the link on the command line, set as the default for the scheme.
// The link then starts a second instance, which hands it to this one.
static void register_link_handler() {
  g_autofree gchar* exe = g_file_read_link("/proc/self/exe", nullptr);
  if (exe == nullptr) {
    return;
  }
  // The specification writes a % as %%, but GLib looks for the program
  // before it reads %%, so it never loads such an entry.
  if (strchr(exe, '%') != nullptr) {
    g_warning("dalbang:// links do not reach the app: its path %s has a %%",
              exe);
    return;
  }
  const std::string exec = exec_argument(exe) + " %u";

  g_autoptr(GKeyFile) entry = g_key_file_new();
  const char* group = G_KEY_FILE_DESKTOP_GROUP;
  g_key_file_set_string(entry, group, G_KEY_FILE_DESKTOP_KEY_TYPE,
                        G_KEY_FILE_DESKTOP_TYPE_APPLICATION);
  g_key_file_set_string(entry, group, G_KEY_FILE_DESKTOP_KEY_NAME, "dalbang");
  g_key_file_set_string(entry, group, G_KEY_FILE_DESKTOP_KEY_EXEC,
                        exec.c_str());
  g_key_file_set_string(entry, group, G_KEY_FILE_DESKTOP_KEY_MIME_TYPE,
                        "x-scheme-handler/dalbang;");
  g_key_file_set_boolean(entry, group, G_KEY_FILE_DESKTOP_KEY_NO_DISPLAY,
                         TRUE);

  g_autofree gchar* dir =
      g_build_filename(g_get_user_data_dir(), "applications", nullptr);
  g_autofree gchar* path =
      g_build_filename(dir, APPLICATION_ID ".desktop", nullptr);
  g_autoptr(GError) error = nullptr;
  if (g_mkdir_with_parents(dir, 0700) != 0 ||
      !g_key_file_save_to_file(entry, path, &error)) {
    g_warning("Cannot write %s, so dalbang:// links do not reach the app: %s",
              path, error != nullptr ? error->message : g_strerror(errno));
    return;
  }

  g_autoptr(GDesktopAppInfo) handler =
      g_desktop_app_info_new(APPLICATION_ID ".desktop");
  if (handler == nullptr ||
      !g_app_info_set_as_default_for_type(G_APP_INFO(handler),
                                          "x-scheme-handler/dalbang", &error)) {
    g_warning("Cannot make the app the handler of dalbang:// links: %s",
              error != nullptr ? error->message : "no such desktop entry");
  }
}

// Implements GApplication::startup, which runs in the first instance only.
static void my_application_startup(GApplication* application) {
  register_link_handler();

  G_APPLICATION_CLASS(my_application_parent_class)->startup(application);
}

// Implements GApplication::shutdown.
static void my_application_shutdown(GApplication* application) {
  // MyApplication* self = MY_APPLICATION(object);

  // Perform any actions required at application shutdown.

  G_APPLICATION_CLASS(my_application_parent_class)->shutdown(application);
}

// Implements GObject::dispose.
static void my_application_dispose(GObject* object) {
  MyApplication* self = MY_APPLICATION(object);
  g_clear_pointer(&self->dart_entrypoint_arguments, g_strfreev);
  G_OBJECT_CLASS(my_application_parent_class)->dispose(object);
}

static void my_application_class_init(MyApplicationClass* klass) {
  G_APPLICATION_CLASS(klass)->activate = my_application_activate;
  G_APPLICATION_CLASS(klass)->local_command_line =
      my_application_local_command_line;
  G_APPLICATION_CLASS(klass)->startup = my_application_startup;
  G_APPLICATION_CLASS(klass)->shutdown = my_application_shutdown;
  G_OBJECT_CLASS(klass)->dispose = my_application_dispose;
}

static void my_application_init(MyApplication* self) {}

MyApplication* my_application_new() {
  // Set the program name to the application ID, which helps various systems
  // like GTK and desktop environments map this running application to its
  // corresponding .desktop file. This ensures better integration by allowing
  // the application to be recognized beyond its binary name.
  g_set_prgname(APPLICATION_ID);

  return MY_APPLICATION(g_object_new(my_application_get_type(),
                                     "application-id", APPLICATION_ID, "flags",
                                     G_APPLICATION_HANDLES_COMMAND_LINE |
                                         G_APPLICATION_HANDLES_OPEN,
                                     nullptr));
}
