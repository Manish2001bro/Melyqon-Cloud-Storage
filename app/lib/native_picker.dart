import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/services.dart';

class PickedItem {
  PickedItem(this.uri, this.name, this.size, this.mime);
  final String uri, name, mime;
  final int size;
}

/// Android only. Picks files without copying them: the engine reads each file
/// straight from its source through a file descriptor, so a 4 GB video does
/// not become 4 GB of app cache. Also makes previews from the content URI and
/// keeps the process alive (foreground service) while transfers run.
class NativePicker {
  static const _chan = MethodChannel('com.melyqon.cloudstorage/core');

  static bool get supported => Platform.isAndroid;

  static Future<List<PickedItem>> pick({List<String>? mimeTypes}) async {
    final r = await _chan.invokeListMethod<Map<dynamic, dynamic>>('pickFiles', {'mimeTypes': mimeTypes});
    return [
      for (final m in r ?? const <Map<dynamic, dynamic>>[])
        PickedItem(m['uri'] as String, m['name'] as String, (m['size'] as num).toInt(), (m['mime'] as String?) ?? 'application/octet-stream')
    ];
  }

  /// A fresh descriptor; the engine closes it.
  static Future<int> openFd(String uri) async => (await _chan.invokeMethod<int>('openFd', {'uri': uri}))!;

  static Future<Uint8List?> thumb(String uri, String mime) async {
    try {
      return await _chan.invokeMethod<Uint8List>('thumbFromUri', {'uri': uri, 'mime': mime, 'maxWidth': 320});
    } catch (_) {
      return null;
    }
  }

  static bool _alive = false;

  static Future<void> keepAlive(bool on, {String? text}) async {
    if (!supported || on == _alive) return;
    _alive = on;
    try {
      await _chan.invokeMethod<void>('keepAlive', {'on': on, 'text': text});
    } catch (_) {}
  }
}
