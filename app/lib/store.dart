import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:shared_preferences/shared_preferences.dart';

/// Secrets live in the OS secure store (Keychain / Android Keystore-backed
/// storage / Windows Credential store via DPAPI / libsecret). Nothing secret
/// is ever written to a file by Melyqon.
class SecureVault {
  static const _s = FlutterSecureStorage(
    aOptions: AndroidOptions(encryptedSharedPreferences: true, resetOnError: true),
    mOptions: MacOsOptions(accessibility: KeychainAccessibility.first_unlock),
    iOptions: IOSOptions(accessibility: KeychainAccessibility.first_unlock),
  );

  Future<String?> get cookie => _read('session_cookie');
  Future<void> setCookie(String v) => _s.write(key: 'session_cookie', value: v);

  Future<String?> get dek => _read('vault_dek');
  Future<void> setDek(String v) => _s.write(key: 'vault_dek', value: v);

  Future<void> clearDek() => _s.delete(key: 'vault_dek');
  Future<void> clearAll() async {
    await _s.delete(key: 'session_cookie');
    await _s.delete(key: 'vault_dek');
  }

  Future<String?> _read(String k) async {
    try {
      return await _s.read(key: k);
    } catch (_) {
      return null; // e.g. no keyring on a bare Linux session
    }
  }
}

class Prefs {
  Prefs(this._p);
  final SharedPreferences _p;

  static Future<Prefs> load() async => Prefs(await SharedPreferences.getInstance());

  bool get autoMount => _p.getBool('autoMount') ?? true;
  set autoMount(bool v) => _p.setBool('autoMount', v);

  String get cacheMode => _p.getString('cacheMode') ?? 'writes';
  set cacheMode(String v) => _p.setString('cacheMode', v);

  int get cacheGb => _p.getInt('cacheGb') ?? 2;
  set cacheGb(int v) => _p.setInt('cacheGb', v);

  String get mountPoint => _p.getString('mountPoint') ?? '';
  set mountPoint(String v) => _p.setString('mountPoint', v);

  bool get rememberDevice => _p.getBool('rememberDevice') ?? true;
  set rememberDevice(bool v) => _p.setBool('rememberDevice', v);
}
