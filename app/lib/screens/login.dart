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
  bool _checking = false;
  bool signingIn = false;
  int _netTries = 0;
  InAppWebViewController? ctl;
  String? note;

  Future<void> _check([Uri? current]) async {
    if (done || _checking) return;
    _checking = true;
    try {
      final c = await AppState.readCookies(current);
      if (c == null) return;
      done = true;
      if (mounted) setState(() { signingIn = true; note = null; });
      var res = await widget.state.loginWithCookie(c);
      // A slow network is not a failed login: wait and try again.
      while (res == 'network' && _netTries < 3) {
        _netTries++;
        if (mounted) setState(() => note = 'TeraBox is slow. Trying again…');
        await Future<void>.delayed(const Duration(seconds: 3));
        res = await widget.state.loginWithCookie(c);
      }
      if (res != 'ok') {
        done = false;
        _netTries = 0;
        if (mounted) {
          setState(() {
            signingIn = false;
            note = res == 'network'
                ? 'TeraBox is slow or unreachable. Check your connection, then tap “I have signed in”.'
                : 'Signed in, but TeraBox did not accept the session. Try again.';
          });
        }
      }
    } finally {
      _checking = false;
    }
  }

  void _load(String url) =>
      ctl?.loadUrl(urlRequest: URLRequest(url: WebUri(url)));

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: const Text('Sign in to TeraBox'),
        leading: IconButton(icon: const Icon(Icons.arrow_back), onPressed: signingIn ? null : widget.onBack),
        actions: [
          PopupMenuButton<String>(
            tooltip: 'Other pages',
            onSelected: _load,
            itemBuilder: (_) => [
              PopupMenuItem(value: widget.state.loginUrl, child: const Text('Login page')),
              const PopupMenuItem(value: 'https://www.terabox.com/main', child: Text('My files page')),
              const PopupMenuItem(value: 'https://www.terabox.com/wap/outlogin/login', child: Text('Alternative login page')),
              const PopupMenuItem(value: 'https://www.terabox.com', child: Text('TeraBox home')),
            ],
          ),
        ],
      ),
      body: Stack(children: [
        Column(children: [
          Container(
            width: double.infinity,
            color: Theme.of(context).colorScheme.secondaryContainer,
            padding: const EdgeInsets.all(12),
            child: Text(
              note ??
                  'Tap “Log in” on the TeraBox page (use the page’s ☰ menu if you don’t see it) and sign in. '
                      'This is a one-time sign-in: the TeraBox app’s own login can’t be shared with other apps. '
                      'You will continue automatically.',
              style: TextStyle(color: Theme.of(context).colorScheme.onSecondaryContainer),
            ),
          ),
          Expanded(
            child: InAppWebView(
              initialUrlRequest: URLRequest(url: WebUri(widget.state.loginUrl)),
              initialSettings: InAppWebViewSettings(
                javaScriptEnabled: true,
                thirdPartyCookiesEnabled: true,
                sharedCookiesEnabled: true,
                // Desktop layout shows a visible "Log in" button in the header.
                preferredContentMode: UserPreferredContentMode.DESKTOP,
              ),
              onWebViewCreated: (c) => ctl = c,
              onLoadStop: (c, url) => _check(url?.uriValue),
              onUpdateVisitedHistory: (c, url, _) => _check(url?.uriValue),
            ),
          ),
          SafeArea(
            top: false,
            child: TextButton(
              onPressed: signingIn ? null : () => _check(),
              child: const Text('I have signed in — continue'),
            ),
          ),
        ]),
        // Feedback the moment the cookie is found, instead of a frozen page.
        if (signingIn)
          Positioned.fill(
            child: ColoredBox(
              color: Theme.of(context).colorScheme.surface,
              child: Center(
                child: ListenableBuilder(
                  listenable: widget.state,
                  builder: (_, __) => Column(mainAxisSize: MainAxisSize.min, children: [
                    const CircularProgressIndicator(),
                    const SizedBox(height: 18),
                    Text(note ?? widget.state.status),
                  ]),
                ),
              ),
            ),
          ),
      ]),
    );
  }
}
