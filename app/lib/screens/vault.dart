import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../app_state.dart';

Widget _frame(BuildContext context, String title, String sub, List<Widget> kids) {
  return Scaffold(
    body: Center(
      child: SingleChildScrollView(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 440),
          child: Padding(
            padding: const EdgeInsets.all(28),
            child: Column(mainAxisSize: MainAxisSize.min, crossAxisAlignment: CrossAxisAlignment.stretch, children: [
              const Icon(Icons.lock_outline, size: 48),
              const SizedBox(height: 14),
              Text(title, style: Theme.of(context).textTheme.headlineSmall, textAlign: TextAlign.center),
              const SizedBox(height: 8),
              Text(sub, textAlign: TextAlign.center),
              const SizedBox(height: 22),
              ...kids,
            ]),
          ),
        ),
      ),
    ),
  );
}

class VaultSetupScreen extends StatefulWidget {
  const VaultSetupScreen({super.key, required this.state});
  final AppState state;
  @override
  State<VaultSetupScreen> createState() => _VaultSetupScreenState();
}

class _VaultSetupScreenState extends State<VaultSetupScreen> {
  final pw = TextEditingController();
  final pw2 = TextEditingController();
  String? recovery;
  bool saved = false, busy = false;
  String? err;

  Future<void> _create() async {
    if (pw.text != pw2.text) {
      setState(() => err = 'Passwords do not match.');
      return;
    }
    setState(() { busy = true; err = null; });
    final r = await widget.state.createVault(pw.text);
    setState(() { busy = false; recovery = r; err = r == null ? widget.state.message : null; });
  }

  @override
  Widget build(BuildContext context) {
    if (recovery != null) {
      return _frame(context, 'Save your recovery key',
          'If you forget your master password, this key is the ONLY way to get your files back. Melyqon cannot recover it for you.', [
        Container(
          padding: const EdgeInsets.all(16),
          decoration: BoxDecoration(
              border: Border.all(color: Theme.of(context).colorScheme.outline),
              borderRadius: BorderRadius.circular(12)),
          child: SelectableText(recovery!,
              textAlign: TextAlign.center,
              style: const TextStyle(fontFamily: 'monospace', fontSize: 18, letterSpacing: 1.2)),
        ),
        TextButton.icon(
            onPressed: () => Clipboard.setData(ClipboardData(text: recovery!)),
            icon: const Icon(Icons.copy),
            label: const Text('Copy')),
        CheckboxListTile(
            value: saved,
            onChanged: (v) => setState(() => saved = v ?? false),
            title: const Text('I stored it somewhere safe (not only on this device)')),
        const SizedBox(height: 8),
        FilledButton(
            onPressed: saved ? widget.state.finishVaultSetup : null,
            child: const Text('Continue')),
      ]);
    }
    return _frame(context, 'Create your master password',
        'It encrypts file names and contents on this device. Use a long passphrase (10+ characters). It is never sent anywhere.', [
      TextField(controller: pw, obscureText: true, decoration: const InputDecoration(labelText: 'Master password', border: OutlineInputBorder())),
      const SizedBox(height: 12),
      TextField(controller: pw2, obscureText: true, decoration: const InputDecoration(labelText: 'Repeat password', border: OutlineInputBorder())),
      if (err != null) Padding(padding: const EdgeInsets.only(top: 12), child: Text(err!, style: TextStyle(color: Theme.of(context).colorScheme.error))),
      const SizedBox(height: 18),
      FilledButton(onPressed: busy ? null : _create, child: Text(busy ? 'Creating…' : 'Create encrypted drive')),
    ]);
  }
}

class UnlockScreen extends StatefulWidget {
  const UnlockScreen({super.key, required this.state});
  final AppState state;
  @override
  State<UnlockScreen> createState() => _UnlockScreenState();
}

class _UnlockScreenState extends State<UnlockScreen> {
  final pw = TextEditingController();
  bool recovery = false, busy = false;

  Future<void> _go() async {
    setState(() => busy = true);
    await widget.state.unlock(
        password: recovery ? null : pw.text, recoveryKey: recovery ? pw.text : null);
    if (mounted) setState(() => busy = false);
  }

  @override
  Widget build(BuildContext context) {
    final msg = widget.state.message;
    return _frame(context, 'Unlock your drive',
        recovery ? 'Enter your recovery key.' : 'Enter your master password.', [
      TextField(
          controller: pw,
          obscureText: !recovery,
          autofocus: true,
          onSubmitted: (_) => _go(),
          decoration: InputDecoration(
              labelText: recovery ? 'Recovery key' : 'Master password',
              border: const OutlineInputBorder())),
      if (msg != null) Padding(padding: const EdgeInsets.only(top: 12), child: Text(msg, style: TextStyle(color: Theme.of(context).colorScheme.error))),
      const SizedBox(height: 18),
      FilledButton(onPressed: busy ? null : _go, child: Text(busy ? 'Unlocking…' : 'Unlock')),
      TextButton(
          onPressed: () => setState(() { recovery = !recovery; pw.clear(); }),
          child: Text(recovery ? 'Use master password' : 'Forgot password? Use recovery key')),
      TextButton(onPressed: widget.state.logout, child: const Text('Sign out of TeraBox')),
    ]);
  }
}
