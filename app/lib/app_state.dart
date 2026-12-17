import 'dart:async';
import 'dart:io';

import 'package:file_picker/file_picker.dart';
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
  int sessionEpoch = 0; // bumps after a silent refresh so screens reload
  DateTime _lastOk = DateTime.now();
  Future<bool>? _refreshing;

  Future<void> boot() async {
    try {
      prefs = await Prefs.load();
      await core.start();
      if (core.isMobile) {
        // Leftover copies of picked files from an interrupted session.
        try {
          await FilePicker.platform.clearTemporaryFiles();
        } catch (_) {}
      }
      await _syncState();
      final cookie = await secure.cookie;
      if (cookie == null) return _go(Phase.needLogin);
      final r = await core.rpc('melyqon/session/set', {'cookie': cookie});
      if (r['ok'] != true) {
        // Stored cookie is stale. The browser/web view session is often still
        // alive, so try to pick it up silently before bothering the user.
        if (!await trySilentRefresh()) {
          message = 'Please sign in to TeraBox again.';
          return _go(Phase.needLogin);
        }
      } else {
        _lastOk = DateTime.now();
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

  String _snap = '';

  /// Reads the engine state. Returns true only when something the UI shows has
  /// changed, so an idle app does not rebuild its screens every few seconds.
  Future<bool> _syncState() async {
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
    var recovered = false;
    if (phase == Phase.ready && s['session'] == 'expired') {
      recovered = true;
      await _recoverSession();
    }
    final snap = '${s['session']}|${s['vault']}|${mounts.join(',')}|$notice|$mountSupported';
    final changed = recovered || snap != _snap;
    _snap = snap;
    return changed;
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
    _lastOk = DateTime.now();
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
    _poll = Timer.periodic(const Duration(seconds: 4), (_) async {
      try {
        if (await _syncState()) notifyListeners();
      } catch (_) {}
    });
    if (mountSupported && prefs.autoMount && mounts.isEmpty) {
      await mount();
    }
  }

  // ---- silent session recovery ------------------------------------------

  /// Re-acquires the session without any UI. The engine already adopts cookies
  /// TeraBox re-issues on normal traffic; this covers the case where it still
  /// says the session is dead:
  ///  * mobile  - a hidden web view re-reads the persistent cookie jar
  ///  * desktop - the engine asks an invisible browser (saved profile)
  /// Concurrent callers share one attempt.
  Future<bool> trySilentRefresh() {
    return _refreshing ??= _silentRefresh().whenComplete(() => _refreshing = null);
  }

  Future<bool> _silentRefresh() async {
    try {
      String? cookie;
      if (core.isMobile) {
        cookie = await _headlessCookie();
        if (cookie == null) return false;
        final r = await core.rpc('melyqon/session/set', {'cookie': cookie});
        if (r['ok'] != true) return false;
      } else {
        final r = await core.rpc('melyqon/session/silentRefresh');
        if (r['ok'] != true) return false;
        cookie = r['cookie'] as String?;
      }
      if (cookie != null) await secure.setCookie(cookie);
      _lastOk = DateTime.now();
      return true;
    } catch (_) {
      return false;
    }
  }

  /// Only when the silent attempt failed does the user see a prompt.
  Future<void> _recoverSession() async {
    if (await trySilentRefresh()) {
      sessionEpoch++;
      notifyListeners();
      return;
    }
    message = 'Please sign in to TeraBox again to continue.';
    _poll?.cancel();
    _go(Phase.needLogin);
  }

  /// Screens call this after a failed request so recovery starts immediately
  /// instead of waiting for the next poll.
  Future<void> sessionCheck() async {
    try {
      if (await _syncState()) notifyListeners();
    } catch (_) {}
  }

  /// Called when the app returns to the foreground.
  Future<void> onResume() async {
    if (phase != Phase.ready) return;
    await sessionCheck();
    // Refresh well before TeraBox would expire the session.
    if (phase == Phase.ready && DateTime.now().difference(_lastOk) > const Duration(hours: 12)) {
      unawaited(trySilentRefresh());
    }
  }

  Future<String?> _headlessCookie() async {
    for (final url in const ['https://www.terabox.com/main', 'https://www.terabox.com']) {
      final done = Completer<String?>();
      final web = HeadlessInAppWebView(
        initialUrlRequest: URLRequest(url: WebUri(url)),
        initialSettings: InAppWebViewSettings(
          thirdPartyCookiesEnabled: true,
          sharedCookiesEnabled: true,
          preferredContentMode: UserPreferredContentMode.DESKTOP,
        ),
        onLoadStop: (c, u) async {
          // give the site a moment to re-issue its cookies
          await Future<void>.delayed(const Duration(seconds: 2));
          if (!done.isCompleted) done.complete(await readCookies(u?.uriValue));
        },
      );
      try {
        await web.run();
        final c = await done.future.timeout(const Duration(seconds: 20), onTimeout: () => null);
        if (c != null) return c;
      } catch (_) {
      } finally {
        try {
          await web.dispose();
        } catch (_) {}
      }
    }
    return null;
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
