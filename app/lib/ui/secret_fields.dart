import 'package:material_ui/material_ui.dart';

import '../api/api.dart';

/// The words a person reads for each value field.
String fieldLabel(String field) => switch (field) {
  'password' => 'Password',
  'number' => 'Card number',
  'expiry' => 'Expiry (MM/YY)',
  'security_code' => 'Security code',
  'holder' => 'Name on the card',
  'billing_address' => 'Billing address',
  'name' => 'Name',
  'address' => 'Address',
  'phone' => 'Phone',
  'email' => 'Email',
  _ => 'Value',
};

/// SecretFields holds the value fields of one vault kind. Every field is
/// obscured, and take empties them as it hands their values over, so a
/// value stays on screen no longer than the person takes to send it. An
/// obscured field takes a paste, so a value can come from a password
/// manager, and gives no copy or cut. It holds one line, as Flutter
/// obscures no other kind of field.
final class SecretFields {
  SecretFields(this.kind)
    : _controllers = {for (final f in kind.fields) f: TextEditingController()};

  final VaultKind kind;
  final Map<String, TextEditingController> _controllers;

  /// Whether the fields a new item needs are filled: each needed field, or
  /// for a contact any one field.
  bool get complete => kind.needed.isEmpty
      ? _controllers.values.any((c) => c.text.isNotEmpty)
      : kind.needed.every((f) => _controllers[f]!.text.isNotEmpty);

  /// take returns the typed values and clears every field.
  Map<String, Secret> take() {
    final values = {
      for (final MapEntry(:key, :value) in _controllers.entries)
        key: Secret(value.text),
    };
    for (final c in _controllers.values) {
      c.clear();
    }
    return values;
  }

  void dispose() {
    for (final c in _controllers.values) {
      c.clear();
      c.dispose();
    }
  }

  /// fields builds one obscured field per value; needed fields say so,
  /// unless onUpdate, when an empty field keeps the stored value.
  List<Widget> fields({VoidCallback? onChanged, bool onUpdate = false}) => [
    for (final MapEntry(key: field, value: controller) in _controllers.entries)
      Padding(
        padding: const EdgeInsets.only(top: 8),
        child: TextField(
          controller: controller,
          obscureText: true,
          autocorrect: false,
          enableSuggestions: false,
          maxLines: 1,
          decoration: InputDecoration(
            labelText: fieldLabel(field),
            helperText: onUpdate
                ? 'Empty keeps the saved value'
                : (kind.needed.contains(field) ? 'Needed' : null),
          ),
          onChanged: (_) => onChanged?.call(),
        ),
      ),
  ];
}
