import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_inappwebview/flutter_inappwebview.dart';

import '../app_state.dart';

class LoginScreen extends StatefulWidget {
  const LoginScreen({super.key, required this.state});
  final AppState state;
  @override
  State<LoginScreen> createState() => _LoginScreenState();
}

class _LoginScreenState extends State<LoginScreen> {
  bool busy = false;
  bool web = false;

  Future<void> _desktopLogin() async {
    setState(() => busy = true);
    try {
      await widget.state.loginDesktop();
    } finally {
      if (mounted) setState(() => busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    if (web) return _MobileWebLogin(state: widget.state, onBack: () => setState(() => web = false));
    final s = widget.state;
    return Scaffold(
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 420),
          child: Padding(
            padding: const EdgeInsets.all(28),
            child: Column(mainAxisSize: MainAxisSize.min, children: [
              Image.asset('assets/icon/icon.png', width: 84),
              const SizedBox(height: 18),
              Text('Melyqon Cloud Storage',
                  style: Theme.of(context).textTheme.headlineSmall),
              const SizedBox(height: 8),
              const Text(
                'Sign in to your TeraBox account once. Your files are encrypted on this device before they leave it.',
                textAlign: TextAlign.center,
              ),
              if (s.message != null) ...[
                const SizedBox(height: 16),
                Text(s.message!,
                    style: TextStyle(color: Theme.of(context).colorScheme.error),
                    textAlign: TextAlign.center),
              ],
              const SizedBox(height: 24),
              FilledButton.icon(
                icon: busy
                    ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2))
                    : const Icon(Icons.login),
                label: Text(busy ? 'Waiting for sign-in…' : 'Sign in with TeraBox'),
                onPressed: busy
                    ? null
                    : (Platform.isAndroid || Platform.isIOS)
                        ? () => setState(() => web = true)
                        : _desktopLogin,
              ),
              const SizedBox(height: 12),
              const Text('Melyqon never sees your TeraBox password.',
                  style: TextStyle(fontSize: 12)),
            ]),
          ),
        ),
      ),
    );
  }
}

class _MobileWebLogin extends StatefulWidget {
  const _MobileWebLogin({required this.state, required this.onBack});
  final AppState state;
  final VoidCallback onBack;
  @override
  State<_MobileWebLogin> createState() => _MobileWebLoginState();
}

class _MobileWebLoginState extends State<_MobileWebLogin> {
  bool done = false;

  Future<void> _check() async {
    if (done) return;
    final c = await AppState.readCookies();
    if (c == null) return;
    done = true;
    final ok = await widget.state.loginWithCookie(c);
    if (!ok) done = false;
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: const Text('Sign in to TeraBox'),
        leading: IconButton(icon: const Icon(Icons.arrow_back), onPressed: widget.onBack),
      ),
      body: InAppWebView(
        initialUrlRequest: URLRequest(url: WebUri(widget.state.loginUrl)),
        initialSettings: InAppWebViewSettings(
          javaScriptEnabled: true,
          thirdPartyCookiesEnabled: true,
          sharedCookiesEnabled: true,
        ),
        onLoadStop: (c, url) => _check(),
        onUpdateVisitedHistory: (c, url, _) => _check(),
      ),
    );
  }
}
