import 'dart:io';

import 'package:flutter/services.dart';
import 'package:path/path.dart' as p;

/// Android: streams a file from the engine straight into the public
/// Downloads/Melyqon folder (no copy inside the app's own storage).
class Downloader {
  static const _chan = MethodChannel('com.melyqon.cloudstorage/core');
  static final Map<String, void Function(int done, int total)> _progress = {};
  static bool _ready = false;

  static void _init() {
    if (_ready) return;
    _ready = true;
    _chan.setMethodCallHandler((call) async {
      if (call.method == 'dlProgress') {
        final a = Map<String, dynamic>.from(call.arguments as Map);
        _progress[a['id'] as String]?.call((a['done'] as num).toInt(), (a['total'] as num).toInt());
      }
      return null;
    });
  }

  static bool get supported => Platform.isAndroid;

  /// Returns the content URI of the saved file.
  static Future<String> saveToDownloads({
    required String id,
    required String url,
    required String name,
    void Function(int done, int total)? onProgress,
  }) async {
    _init();
    if (onProgress != null) _progress[id] = onProgress;
    try {
      final uri = await _chan.invokeMethod<String>('saveDownload', {'id': id, 'url': url, 'name': name});
      return uri ?? '';
    } finally {
      _progress.remove(id);
    }
  }

  static Future<bool> open(String uri, String name) async {
    try {
      return await _chan.invokeMethod<bool>('openUri', {'uri': uri, 'name': name}) ?? false;
    } catch (_) {
      return false;
    }
  }

  /// Desktop / iPhone: stream the decrypted file over the engine's parallel
  /// download path into [destDir]. Written as ".part" and renamed when whole,
  /// so a cancelled or failed download never leaves a broken file behind.
  static Future<String> saveToFile({
    required String url,
    required String destDir,
    required String name,
    void Function(int done, int total)? onProgress,
  }) async {
    await Directory(destDir).create(recursive: true);
    var target = File(p.join(destDir, name));
    for (var n = 1; await target.exists(); n++) {
      target = File(p.join(destDir, '${p.basenameWithoutExtension(name)} ($n)${p.extension(name)}'));
    }
    final part = File('${target.path}.part');
    final client = HttpClient();
    try {
      final resp = await (await client.getUrl(Uri.parse(url))).close();
      if (resp.statusCode >= 400) throw Exception('Server returned ${resp.statusCode}');
      final total = resp.contentLength;
      var done = 0;
      final clock = Stopwatch()..start();
      var last = 0;
      final sink = part.openWrite();
      try {
        await for (final chunk in resp) {
          sink.add(chunk);
          done += chunk.length;
          if (clock.elapsedMilliseconds - last > 150) {
            last = clock.elapsedMilliseconds;
            onProgress?.call(done, total);
          }
        }
        await sink.flush();
      } finally {
        await sink.close();
      }
      onProgress?.call(done, total);
      await part.rename(target.path);
      return target.path;
    } catch (_) {
      try {
        if (await part.exists()) await part.delete();
      } catch (_) {}
      rethrow;
    } finally {
      client.close(force: true);
    }
  }
}
