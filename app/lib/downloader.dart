import 'dart:io';

import 'package:flutter/services.dart';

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
}
