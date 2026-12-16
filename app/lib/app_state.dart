import 'dart:async';
import 'dart:io';

import 'package:flutter/foundation.dart';
import 'package:flutter_inappwebview/flutter_inappwebview.dart';

import 'core_client.dart';
import 'store.dart';

enum Phase { booting, needLogin, needVaultSetup, needUnlock, ready, fatal }

class AppState extends ChangeNotifier {
  final core = CoreClient();
  final secure = SecureVault();
  late Prefs prefs;

  Phase phase = Phase.booting;
  String? message; // shown on login/unlock screens
  String loginUrl = 'https://www.terabox.com/login';
  String? notice; // remote notice from the signed profile
  bool mountSupported = false;
  List<String> mounts = [];
  int _cookieRev = 0;
  Timer? _poll;

  Future<void> boot() async {
    try {
      prefs = await Prefs.load();
      await core.start();
      await _syncState();
      final cookie = await secure.cookie;
      if (cookie == null) return _go(Phase.needLogin);
      final r = await core.rpc('melyqon/session/set', {'cookie': cookie});
      if (r['ok'] != true) {
        message = 'Your session expired. Please sign in again.';
        return _go(Phase.needLogin);
      }
      await _afterSession();
    } catch (e) {
      message = e.toString();
      _go(Phase.fatal);
    }
  }

  void _go(Phase p) {
    phase = p;
    notifyListeners();
  }

  Future<void> _syncState() async {
    final s = await core.rpc('melyqon/state');
    loginUrl = (s['loginUrl'] as String?) ?? loginUrl;
    notice = (s['notice'] as String?)?.isEmpty ?? true ? null : s['notice'] as String;
    mountSupported = s['mountSupported'] == true;
    mounts = [
      for (final m in (s['mounts'] as List? ?? [])) (m as Map)['mountPoint'] as String
    ];
    final rev = (s['cookieRev'] as num?)?.toInt() ?? 0;
    if (rev != _cookieRev && phase == Phase.ready) {
      final ex = await core.rpc('melyqon/session/export');
      if (ex['ok'] == true) await secure.setCookie(ex['cookie'] as String);
    }
    _cookieRev = rev;
    if (phase == Phase.ready && s['session'] == 'expired') {
      await _recoverSession();
    }
  }

  // ---- sign in ----------------------------------------------------------

  /// Desktop: the engine opens a small browser window and captures the cookie.
  Future<void> loginDesktop() async {
    message = null;
    final r = await core.rpc('melyqon/session/browserLogin');
    if (r['ok'] != true) {
      message = r['code'] == 'no_browser'
          ? 'Melyqon needs Microsoft Edge, Chrome, Chromium or Brave installed to sign in.'
          : (r['code'] == 'cancelled'
              ? 'Sign-in window was closed.'
              : (r['message'] as String? ?? 'Sign-in failed.'));
      notifyListeners();
      return;
    }
    await secure.setCookie(r['cookie'] as String);
    await _afterSession();
  }

  /// Mobile: the in-app web view hands us the cookie jar.
  Future<bool> loginWithCookie(String cookie) async {
    final r = await core.rpc('melyqon/session/set', {'cookie': cookie});
    if (r['ok'] != true) return false;
    await secure.setCookie(cookie);
    await _afterSession();
    return true;
  }

  Future<void> _afterSession() async {
    final v = await core.rpc('melyqon/vault/status');
    if (v['ok'] != true) {
      message = v['message'] as String? ?? 'Could not read your vault.';
      return _go(Phase.fatal);
    }
    if (v['exists'] != true) return _go(Phase.needVaultSetup);
    final dek = prefs.rememberDevice ? await secure.dek : null;
    if (dek != null) {
      final u = await core.rpc('melyqon/vault/unlock', {'dek': dek});
      if (u['ok'] == true) return _becomeReady();
      await secure.clearDek();
    }
    _go(Phase.needUnlock);
  }

  // ---- vault --------------------------------------------------------------

  /// Returns the recovery key (show once) or null with [message] set.
  Future<String?> createVault(String password) async {
    final r = await core.rpc('melyqon/vault/create', {'password': password});
    if (r['ok'] != true) {
      message = r['code'] == 'weak_password'
          ? 'Use at least 10 characters. A longer passphrase is safer.'
          : (r['message'] as String? ?? 'Could not create vault.');
      notifyListeners();
      return null;
    }
    if (prefs.rememberDevice) await secure.setDek(r['dek'] as String);
    return r['recoveryKey'] as String;
  }

  Future<void> finishVaultSetup() => _becomeReady();

  Future<bool> unlock({String? password, String? recoveryKey}) async {
    final r = await core.rpc('melyqon/vault/unlock', {
      if (password != null) 'password': password,
      if (recoveryKey != null) 'recoveryKey': recoveryKey,
    });
    if (r['ok'] != true) {
      message = r['code'] == 'bad_password'
          ? 'Wrong password or recovery key.'
          : (r['message'] as String? ?? 'Unlock failed.');
      notifyListeners();
      return false;
    }
    if (prefs.rememberDevice) await secure.setDek(r['dek'] as String);
    await _becomeReady();
    return true;
  }

  Future<void> lock() async {
    await core.rpc('melyqon/vault/lock');
    await secure.clearDek();
    message = null;
    _poll?.cancel();
    _go(Phase.needUnlock);
  }

  Future<String?> changePassword(String pw) async {
    final r = await core.rpc('melyqon/vault/changePassword', {'newPassword': pw});
    if (r['ok'] == true) return null;
    return r['code'] == 'weak_password'
        ? 'Use at least 10 characters.'
        : (r['message'] as String? ?? 'Failed.');
  }

  Future<void> logout() async {
    _poll?.cancel();
    await core.rpc('melyqon/session/clear');
    await secure.clearAll();
    if (core.isMobile) await CookieManager.instance().deleteAllCookies();
    message = null;
    _go(Phase.needLogin);
  }

  Future<void> _becomeReady() async {
    phase = Phase.ready;
    notifyListeners();
    _poll?.cancel();
    _poll = Timer.periodic(const Duration(seconds: 15), (_) async {
      try {
        await _syncState();
        notifyListeners();
      } catch (_) {}
    });
    if (mountSupported && prefs.autoMount && mounts.isEmpty) {
      await mount();
    }
  }

  // ---- silent session recovery ------------------------------------------

  /// The engine rolls the cookie by itself on normal traffic. If TeraBox still
  /// rejects it: mobile re-reads the web view's persistent cookie jar in a
  /// hidden web view (no UI). Desktop asks for a one-click sign-in.
  Future<void> _recoverSession() async {
    if (core.isMobile) {
      final c = await _headlessCookie();
      if (c != null) {
        final r = await core.rpc('melyqon/session/set', {'cookie': c});
        if (r['ok'] == true) {
          await secure.setCookie(c);
          return;
        }
      }
    }
    message = 'Please sign in to TeraBox again to continue.';
    _poll?.cancel();
    _go(Phase.needLogin);
  }

  Future<String?> _headlessCookie() async {
    final done = Completer<String?>();
    final web = HeadlessInAppWebView(
      initialUrlRequest: URLRequest(url: WebUri('https://www.terabox.com/main')),
      onLoadStop: (c, url) async {
        if (!done.isCompleted) done.complete(await readCookies());
      },
    );
    await web.run();
    final out = await done.future.timeout(const Duration(seconds: 25), onTimeout: () => null);
    await web.dispose();
    return out;
  }

  /// Reads the session from the web view's cookie jar. TeraBox often redirects
  /// to a regional domain (terabox.app, 1024terabox.com ...), so the page the
  /// user is currently on is checked first, then every known TeraBox domain.
  static Future<String?> readCookies([Uri? current]) async {
    final jar = CookieManager.instance();
    final hosts = <String>{
      if (current != null && current.host.isNotEmpty) '${current.scheme}://${current.host}',
      for (final d in const [
        'terabox.com', '1024terabox.com', 'terabox.app', '1024tera.com',
        'teraboxapp.com', 'terabox.fun'
      ]) ...['https://www.$d', 'https://$d'],
    };
    for (final h in hosts) {
      try {
        final cookies = await jar.getCookies(url: WebUri(h));
        if (cookies.any((c) => c.name == 'ndus' && ('${c.value}').isNotEmpty)) {
          return cookies.map((c) => '${c.name}=${c.value}').join('; ');
        }
      } catch (_) {}
    }
    return null;
  }

  // ---- mount (desktop) ----------------------------------------------------

  Future<String?> mount() async {
    final r = await core.rpc('melyqon/mount/start', {
      'mountPoint': prefs.mountPoint,
      'cacheMode': prefs.cacheMode,
      'cacheMaxSize': prefs.cacheGb * 1024 * 1024 * 1024,
    });
    await _syncState();
    notifyListeners();
    return r['ok'] == true ? null : (r['message'] as String? ?? 'Mount failed');
  }

  Future<void> unmount() async {
    for (final m in List.of(mounts)) {
      await core.rpc('melyqon/mount/stop', {'mountPoint': m});
    }
    await _syncState();
    notifyListeners();
  }

  Future<void> shutdown() async {
    _poll?.cancel();
    await core.stop();
  }

  bool get isDesktop =>
      Platform.isWindows || Platform.isMacOS || Platform.isLinux;
}
