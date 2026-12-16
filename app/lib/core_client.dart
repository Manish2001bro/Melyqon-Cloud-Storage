import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/services.dart';
import 'package:http/http.dart' as http;
import 'package:path/path.dart' as p;
import 'package:path_provider/path_provider.dart';

const appVersion = '1.0.0';

class CoreException implements Exception {
  CoreException(this.message);
  final String message;
  @override
  String toString() => message;
}

/// Talks to the Go engine. Desktop: a sidecar process. Mobile: the engine
/// runs inside the app (gomobile). Either way the API is the same loopback
/// HTTP interface, so the UI has a single client.
class CoreClient {
  static const _chan = MethodChannel('com.melyqon.cloudstorage/core');

  late String _addr;
  late String _token;
  Process? _proc;

  bool get isMobile => Platform.isAndroid || Platform.isIOS;

  Future<void> start() async {
    final support = await getApplicationSupportDirectory();
    final dataDir = p.join(support.path, 'core');
    await Directory(dataDir).create(recursive: true);
    String line;
    if (isMobile) {
      line = (await _chan.invokeMethod<String>(
          'start', {'dataDir': dataDir, 'version': appVersion}))!;
    } else {
      final exeDir = p.dirname(Platform.resolvedExecutable);
      final exe = p.join(
          exeDir, Platform.isWindows ? 'melyqon-core.exe' : 'melyqon-core');
      _proc = await Process.start(exe, ['-data-dir', dataDir]);
      _proc!.stderr.drain<void>();
      line = await _proc!.stdout
          .transform(utf8.decoder)
          .transform(const LineSplitter())
          .first
          .timeout(const Duration(seconds: 20));
    }
    final j = jsonDecode(line) as Map<String, dynamic>;
    _addr = j['addr'] as String;
    _token = j['token'] as String;
  }

  Future<void> stop() async {
    if (isMobile) {
      await _chan.invokeMethod('stop');
    } else {
      // Closing stdin tells the engine to unmount and exit cleanly.
      try {
        await _proc?.stdin.close();
        await _proc?.exitCode.timeout(const Duration(seconds: 5));
      } catch (_) {
        _proc?.kill();
      }
    }
  }

  Future<Map<String, dynamic>> rpc(String method,
      [Map<String, dynamic>? body]) async {
    final r = await http.post(
      Uri.parse('http://$_addr/rpc/$method'),
      headers: {
        'Authorization': 'Bearer $_token',
        'Content-Type': 'application/json'
      },
      body: jsonEncode(body ?? {}),
    );
    final text = utf8.decode(r.bodyBytes);
    Map<String, dynamic> j = {};
    try {
      j = jsonDecode(text) as Map<String, dynamic>;
    } catch (_) {}
    if (r.statusCode >= 400) {
      throw CoreException(j['error']?.toString() ?? 'HTTP ${r.statusCode}');
    }
    return j;
  }

  /// Authenticated URL of an encrypted thumbnail (decrypted by the engine).
  String thumbUrl(String id) =>
      Uri.http(_addr, '/thumb', {'id': id, 't': _token}).toString();

  /// Authenticated URL that streams the decrypted file with Range support.
  String streamUrl(String vaultPath, {bool download = false}) =>
      Uri.http(_addr, '/stream', {
        'p': vaultPath,
        't': _token,
        if (download) 'dl': '1',
      }).toString();
}
