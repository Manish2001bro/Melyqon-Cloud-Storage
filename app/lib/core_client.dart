import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/foundation.dart';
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

  // One keep-alive client: no new TCP connection for every poll or request.
  final http.Client _http = http.Client();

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

  // No call may hang the UI forever. Long jobs (sign-in window, hashing a huge
  // file, listing a big drive) pass a longer limit explicitly.
  Future<http.Response> _post(String method, Map<String, dynamic>? body, [Duration? timeout]) {
    return _http
        .post(
          Uri.parse('http://$_addr/rpc/$method'),
          headers: {'Authorization': 'Bearer $_token', 'Content-Type': 'application/json'},
          body: jsonEncode(body ?? {}),
        )
        .timeout(timeout ?? const Duration(seconds: 120),
            onTimeout: () => throw CoreException('The engine did not answer ($method)'));
  }

  Future<Map<String, dynamic>> rpc(String method, [Map<String, dynamic>? body, Duration? timeout]) async {
    final r = await _post(method, body, timeout);
    Map<String, dynamic> j = {};
    try {
      // Large replies (a whole-drive listing) are decoded off the UI thread.
      j = r.bodyBytes.length > 64 * 1024
          ? await compute(_decodeJson, r.bodyBytes)
          : (jsonDecode(utf8.decode(r.bodyBytes)) as Map<String, dynamic>);
    } catch (_) {}
    if (r.statusCode >= 400) {
      throw CoreException(j['error']?.toString() ?? 'HTTP ${r.statusCode}');
    }
    return j;
  }

  /// Like [rpc] for replies that are expensive to turn into objects: the raw
  /// body is handed to [parse], which runs in a background isolate.
  Future<T> rpcParsed<T>(String method, Map<String, dynamic>? body, T Function(Uint8List) parse) async {
    final r = await _post(method, body, const Duration(minutes: 5));
    if (r.statusCode >= 400) {
      throw CoreException('HTTP ${r.statusCode}');
    }
    return compute(parse, r.bodyBytes);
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

Map<String, dynamic> _decodeJson(Uint8List bytes) =>
    jsonDecode(utf8.decode(bytes)) as Map<String, dynamic>;
